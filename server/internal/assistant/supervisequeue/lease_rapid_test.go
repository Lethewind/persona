package supervisequeue

import (
	"cmp"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"pgregory.net/rapid"
)

// Model the raw receiver separately from the route exposed while sending.
// All observations of private state are at quiescent action boundaries.
type leaseState struct {
	base, receiver                 string
	attempt                        time.Time
	cursor                         [2]int
	generation                     uint64
	confirmed, published, restored bool
	queued, pending, accepted      bool
}

func (s leaseState) check(t *rapid.T, r *Receipt) {
	base, receiver, confirmed := r.Route()
	if base != s.base || receiver != cmp.Or(s.receiver, s.base) || confirmed != s.confirmed ||
		r.receiver != s.receiver || r.restored != s.restored || r.accepted != s.accepted ||
		!r.attempt.Equal(s.attempt) || r.cursor != s.cursor || r.generation != s.generation ||
		r.published != s.published || r.draining {
		t.Fatalf("receipt %+v, route %q/%q/%v, want %+v", r, base, receiver, confirmed, s)
	}
	for g := uint64(0); g <= s.generation+1; g++ {
		if r.Owns(g) != (g == s.generation) {
			t.Fatalf("ownership of %d at generation %d", g, s.generation)
		}
	}
}

type receiptModel struct {
	receipt *Receipt
	want    leaseState
}

func (m *receiptModel) Sending(t *rapid.T) {
	base := rapid.SampledFrom([]string{"a", "b"}).Draw(t, "base")
	m.want = leaseState{base: base, attempt: time.Unix(17, 0)}
	m.receipt = Sending(base, m.want.attempt)
}

func (m *receiptModel) Bind(t *rapid.T) {
	receiver := rapid.SampledFrom([]string{"", "fork", "other"}).Draw(t, "receiver")
	confirm := rapid.Bool().Draw(t, "confirm")
	save := rapid.Bool().Draw(t, "persist")
	fail := save && rapid.Bool().Draw(t, "fail")
	allowed := !m.want.confirmed
	calls := 0
	var ok bool
	if save {
		ok = m.receipt.BindAndSave(receiver, confirm, func() error {
			calls++
			base, route, bound := m.receipt.Route()
			if base != m.want.base || route != cmp.Or(receiver, base) || bound != confirm {
				t.Fatalf("wrong state at write: %q/%q/%v", base, route, bound)
			}
			if fail {
				return errors.New("write failed")
			}
			return nil
		})
	} else {
		ok = m.receipt.Bind(receiver, confirm)
	}
	if ok != (allowed && !fail) || (calls == 1) != (allowed && save) || calls > 1 {
		t.Fatalf("bind allowed=%v save=%v fail=%v: ok=%v writes=%d", allowed, save, fail, ok, calls)
	}
	if allowed {
		next := cmp.Or(receiver, m.want.base)
		if next != m.want.receiver {
			m.want.cursor = [2]int{}
		}
		m.want.receiver, m.want.confirmed = next, confirm && !fail
		if fail && rapid.Bool().Draw(t, "retry") {
			m.Check(t)
			if !m.receipt.BindAndSave(receiver, true, func() error { return nil }) {
				t.Fatal("retry after rollback rejected")
			}
			m.want.confirmed = true
		}
	}
}

func (m *receiptModel) ScanFork(t *rapid.T) {
	if m.want.receiver == "" {
		m.receipt.Bind("fork", false)
		m.want.receiver = "fork"
	}
	receiver, before := m.want.receiver, m.want.cursor
	next := before
	var failure error
	switch rapid.IntRange(0, 2).Draw(t, "page") {
	case 0:
		next = [2]int{}
	case 1:
		next = [2]int{before[0] + 1, 42}
		failure = errors.New("partial")
	case 2:
		failure = errors.New("unavailable")
	}
	replace := !m.want.confirmed && rapid.Bool().Draw(t, "switch during read")
	saves := 0
	found, err := m.receipt.ScanFork(receiver, func(from, through int) (bool, error, int, int) {
		if [2]int{from, through} != before {
			t.Fatalf("resumed at %d,%d, want %v", from, through, before)
		}
		if replace {
			other := "fork"
			if receiver == other {
				other = "other"
			}
			m.receipt.Bind(other, false)
			m.want.receiver, m.want.cursor = other, [2]int{}
		}
		if failure == nil {
			return true, nil, 99, 100
		}
		return false, failure, next[0], next[1]
	}, func() { saves++ })
	if !replace {
		m.want.cursor = next
	}
	if err != failure || found != (failure == nil) || (saves == 1) != (!replace && before != next) || saves > 1 {
		t.Fatalf("scan %v -> %v replace=%v: found=%v error=%v saves=%d", before, next, replace, found, err, saves)
	}
}

func (m *receiptModel) HoldForWake(t *rapid.T) {
	m.want.generation++
	if got := m.receipt.HoldForWake(); got != m.want.generation {
		t.Fatalf("wake generation %d, want %d", got, m.want.generation)
	}
}

func (m *receiptModel) Check(t *rapid.T) {
	m.want.check(t, m.receipt)
}

func TestRapidReceiptLifecycle(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var m receiptModel
		m.Sending(t)
		t.Repeat(rapid.StateMachineActions(&m))
	})
}

// Slots deliberately share relay names across bases. The last base starts
// with only parked rows. Keys stay fixed so shrinking never depends on map order.
type leaseKey struct{ base, id string }

var leaseSlots = []leaseKey{
	{"a", "x"}, {"b", "x"}, {"a", "y"}, {"b", "y"}, {"parked", "x"}, {"parked", "y"},
}

type leaseRow map[string]any

type documentModel struct {
	receipts    map[leaseKey]*Receipt
	retirements Retirements
	want        map[leaseKey]leaseState
	decisions   map[leaseKey][]bool
	delivered   map[leaseKey]bool
}

func (m *documentModel) install(t *rapid.T, k leaseKey, phase int) {
	s := leaseState{
		base: k.base, receiver: rapid.SampledFrom([]string{k.base, "fork", "peer"}).Draw(t, "route"),
		confirmed: phase%2 == 0, pending: phase >= 2, queued: phase >= 4,
		attempt:    time.Unix(rapid.Int64Range(1, 100).Draw(t, "attempt"), 7).UTC(),
		generation: rapid.Uint64Range(0, 3).Draw(t, "wake"),
	}
	r := Sending(k.base, s.attempt)
	if !s.confirmed && rapid.Bool().Draw(t, "unrouted") {
		s.receiver = ""
	} else {
		r.Bind(s.receiver, s.confirmed)
	}
	for range s.generation {
		r.HoldForWake()
	}
	if from := rapid.IntRange(0, 9).Draw(t, "cursor"); from > 0 && s.receiver != "" {
		s.cursor = [2]int{from, 20}
		r.ScanFork(s.receiver, func(int, int) (bool, error, int, int) {
			return false, errors.New("partial"), from, 20
		}, func() {})
	}
	delete(m.decisions, k)
	m.receipts[k], m.want[k] = r, s
}

func (m *documentModel) Install(t *rapid.T) {
	m.install(t, rapid.SampledFrom(leaseSlots).Draw(t, "slot"), rapid.IntRange(0, 5).Draw(t, "phase"))
}

func (m *documentModel) Stage(t *rapid.T) {
	k := rapid.SampledFrom(leaseSlots).Draw(t, "slot")
	if s, ok := m.want[k]; !ok || !s.confirmed {
		return
	}
	retain := rapid.Bool().Draw(t, "retain")
	m.decisions[k] = append(m.decisions[k], retain)
}

func (m *documentModel) Delivery(t *rapid.T) {
	k := rapid.SampledFrom(leaseSlots).Draw(t, "slot")
	if rapid.Bool().Draw(t, "remember") {
		m.retirements.Remember(k.base, k.id)
		m.delivered[k] = true
	} else {
		if m.retirements.Forget(k.base, k.id) != m.delivered[k] {
			t.Fatalf("wrong delivery removal for %v", k)
		}
		delete(m.delivered, k)
	}
}

// Write a complete snapshot, then discard all process-local pointers.
// A terminal decision dominates every later attempt to retain that lease.
func (m *documentModel) Restart(t *rapid.T) {
	aggregate := map[string]leaseRow{"legacy": {"at": "legacy"}}
	for k, s := range m.want {
		if !s.pending {
			aggregate[k.base] = leaseRow{"at": k.base}
		}
	}
	doc := NewLeaseDocument(aggregate)
	for k, s := range m.want {
		doc.Record(leaseRow{"id": k.id}, m.receipts[k], k.id, s.pending, s.queued)
	}
	doc.Track(&m.retirements)
	rebuilt := map[string]int{}
	for k, decisions := range m.decisions {
		for _, retain := range decisions {
			doc.Stage(m.receipts[k], k.id, retain)
		}
		doc.Stage(m.receipts[k], k.id, true)
		rebuilt[k.base] = 1
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var loaded LeaseDocument[leaseRow]
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	for k, s := range m.want {
		// Check the wire spelling independently of Restore's phase decoder.
		phase := "active"
		if s.queued {
			phase = "queued"
		} else if s.pending {
			phase = "pending"
		}
		if !s.confirmed {
			phase += "_sending"
		}
		rows := loaded.details[k.base][phase][s.receiver]
		if !slices.ContainsFunc(rows, func(row leaseRow) bool { return row["id"] == k.id }) {
			t.Fatalf("missing %v in %s/%s: %s", k, phase, s.receiver, raw)
		}
		if stages := m.decisions[k]; len(stages) > 0 {
			if slices.Contains(stages, false) {
				delete(m.want, k)
				continue
			}
			s.generation++
		}
		if !s.queued || s.confirmed {
			s.attempt = time.Time{}
		}
		s.restored, s.published, s.accepted = !s.confirmed, s.confirmed, s.queued
		m.want[k] = s
	}
	clear(m.decisions)
	clear(m.receipts)
	got := loaded.Restore(func(h leaseRow) string { return h["id"].(string) }, func(base string, h leaseRow, r *Receipt, pending, queued bool) {
		k := leaseKey{base, h["id"].(string)}
		s, ok := m.want[k]
		if !ok || m.receipts[k] != nil || pending != s.pending || queued != s.queued {
			t.Fatalf("unexpected install %v pending=%v queued=%v in %s", k, pending, queued, raw)
		}
		m.receipts[k] = r
	})
	if len(got) != len(aggregate) {
		t.Fatalf("aggregate %v, want %v", got, aggregate)
	}
	for base := range aggregate {
		if got[base]["at"] != base {
			t.Fatalf("lost aggregate for %q in %s", base, raw)
		}
	}
	compact := map[string]int{}
	loaded.Compact(func(base string) { compact[base]++ })
	if !maps.Equal(compact, rebuilt) {
		t.Fatalf("rebuilt %v, want %v", compact, rebuilt)
	}
	m.retirements = Retirements{}
	loaded.Committed(&m.retirements)
	if len(m.retirements.live) != len(m.want) {
		t.Fatalf("wrong live set in %s", raw)
	}
	for k, r := range m.receipts {
		if !m.retirements.live[r] {
			t.Fatalf("missing live receipt %v", k)
		}
	}
}

func (m *documentModel) Recover(t *rapid.T) {
	var obs Observations[leaseKey]
	var restored, missing, lookups, checks []leaseKey
	type status struct{ present, known bool }
	queue := map[leaseKey]status{}
	for _, k := range leaseSlots {
		obs.Include(k, m.receipts[k], "node", k.id, time.Unix(1, 0))
		if m.want[k].restored {
			restored = append(restored, k)
			q := status{rapid.Bool().Draw(t, "present"), rapid.Bool().Draw(t, "known")}
			queue[k] = q
			if q.known && !q.present {
				missing = append(missing, k)
			}
		}
	}
	obs.Recover(func(base, id string, k leaseKey) (bool, bool) {
		lookups = append(lookups, leaseKey{base, id})
		if k != (leaseKey{base, id}) {
			t.Fatalf("wrong lookup identity %v", k)
		}
		return queue[k].present, queue[k].known
	}, func(base, machine, receiver string, k leaseKey) {
		if base != k.base || machine != "node" || receiver != cmp.Or(m.want[k].receiver, k.base) {
			t.Fatalf("wrong recovery route for %v: %s/%s/%s", k, base, machine, receiver)
		}
		checks = append(checks, k)
	})
	if !slices.Equal(lookups, restored) {
		t.Fatalf("lookups %v, want %v", lookups, restored)
	}
	if !slices.Equal(checks, missing) {
		t.Fatalf("checks %v, want %v", checks, missing)
	}
}

func (m *documentModel) Check(t *rapid.T) {
	if len(m.receipts) != len(m.want) || len(m.retirements.Outstanding()) != len(m.delivered) {
		t.Fatalf("got %d leases, %v outstanding, want %v, %v", len(m.receipts), m.retirements.Outstanding(), m.want, m.delivered)
	}
	for _, k := range leaseSlots {
		if m.retirements.Delivered(k.base, k.id) != m.delivered[k] {
			t.Fatalf("wrong delivery marker for %v", k)
		}
		if s, ok := m.want[k]; ok {
			s.check(t, m.receipts[k])
		}
	}
}

func TestRapidLeaseRestart(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := documentModel{
			receipts: map[leaseKey]*Receipt{}, want: map[leaseKey]leaseState{},
			decisions: map[leaseKey][]bool{}, delivered: map[leaseKey]bool{},
		}
		for phase, k := range leaseSlots {
			m.install(t, k, phase)
		}
		m.Restart(t)
		m.Recover(t)
		t.Repeat(rapid.StateMachineActions(&m))
		m.Restart(t)
		m.Check(t)
	})
}

func sameLeaseMachine(a, b string) bool { return a == b }

// An incomplete opening may reserve a position, but can neither authorize
// a wake nor enter the durable prefix until its own evidence is available.
func TestRapidOrderedReceiptEnds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		at := time.Unix(10, 0)
		r := Sending("base", at)
		n := rapid.IntRange(2, 7).Draw(t, "ends")
		gap := rapid.IntRange(-1, n-1).Draw(t, "incomplete")
		proves := rapid.Bool().Draw(t, "matching reread")
		keep := rapid.Bool().Draw(t, "keep last")
		var events, want []int
		var generation uint64
		var first *Result[int]
		// Positive events are take attempts, negative ones are timer callbacks.
		for i := 0; i < n; i++ {
			var obs Observations[int]
			obs.Include(i+1, r, "node", "id", at)
			if !r.Owns(0) || obs.leases[0].promised["fork"] != uint64(i) || obs.leases[0].promised["base"] != 0 {
				t.Fatalf("live or promised generation at end %d: %+v", i, obs.leases[0])
			}
			reads := 0
			read := func(string) (string, int) {
				reads++
				if i == gap {
					if reads == 1 {
						return "", supervisepure.UnknownInput
					}
					if !proves {
						return "foreign", supervisepure.RelayInput
					}
				}
				if i == 0 {
					return "id", supervisepure.RelayInput
				}
				return "", supervisepure.WakeInput
			}
			retain := i+1 < n || keep
			take := func(base string, id int, g uint64, interrupted bool) int {
				events = append(events, id)
				if base != "base" || id != i+1 || g != uint64(i) || interrupted {
					t.Fatalf("end %d taken as %s/%d/%d interrupted=%v", i, base, id, g, interrupted)
				}
				if i == 0 {
					// A new end observed before the first take can register
					// during drain. It belongs behind every earlier end.
					readAgain := func(string) (string, int) { return "id", supervisepure.RelayInput }
					late := func(_ string, _ int, stale uint64, _ bool) int {
						events = append(events, n+1)
						if stale != 0 || r.Owns(stale) {
							t.Fatalf("old observation took generation %d", stale)
						}
						return 0
					}
					_, pending := ResolveEnd(obs, "node", "fork", "base", sameLeaseMachine, readAgain, late, nil, nil, at, false)
					if pending == nil {
						t.Fatal("reentrant end bypassed the queue")
					}
					pending.Then(func(int) { events = append(events, -n-1) })
				}
				if !r.Owns(g) {
					return 0
				}
				if retain {
					r.HoldForWake()
				}
				return id
			}
			value, wait := ResolveEnd(obs, "node", "fork", "base", sameLeaseMachine, read, take, nil, nil, at, retain)
			if value != 0 || wait == nil || reads != 1 || len(events) > 0 || len(r.ends) != i+1 {
				t.Fatalf("end %d escaped registration: value=%d events=%v", i, value, events)
			}
			if i == 0 {
				first = wait
			}
			if i != gap || proves {
				want = append(want, i+1)
			}
			accepted := gap < 0 || i < gap || proves
			expected := 0
			if accepted {
				expected = i + 1
				if retain {
					generation++
				}
			}
			wantReads := 1
			if i == gap {
				wantReads++
			}
			wait.Then(func(v int) {
				events = append(events, -i-1)
				if v != expected || !r.Owns(generation) || reads != wantReads {
					t.Fatalf("end %d got %d at %d after %d reads, want %d at %d", i, v, r.generation, reads, expected, generation)
				}
				r.Confirm("other")
			})
		}
		if !r.Bind("fork", true) || !r.Owns(0) {
			t.Fatal("premature advancement")
		}
		doc := NewLeaseDocument(map[string]int{})
		doc.Record(1, r, "id", false, false)
		prefix := n
		if gap >= 0 {
			prefix = gap
		} else if !keep {
			prefix = 0
		}
		if next, ok := doc.next["base"]["id"]; ok != (gap != 0) || next != uint64(prefix) {
			t.Fatalf("durable prefix %d (present=%v), ends=%d gap=%d keep=%v", next, ok, n, gap, keep)
		}
		if gap != 0 {
			doc.Stage(r, "id", true)
			if doc.next["base"]["id"] != uint64(prefix) {
				t.Fatal("retain replaced a verified successor")
			}
		}

		if gap != 0 || proves {
			want = append(want, n+1)
		}
		for i := range n {
			want = append(want, -i-1)
		}
		if gap != 0 || proves {
			want = append(want, -n-1)
		}
		firstValue := 1
		if gap == 0 && !proves {
			firstValue = 0
		}
		var callbacks []int
		concurrent := make([]int, rapid.IntRange(2, 5).Draw(t, "subscribers"))
		first.Then(func(v int) {
			callbacks = append(callbacks, 1)
			// The current batch must finish before any concurrent subscriber.
			var group sync.WaitGroup
			for i := range concurrent {
				group.Go(func() {
					first.Then(func(got int) {
						callbacks = append(callbacks, 3)
						concurrent[i]++
						if got != v {
							t.Fatalf("result changed from %d to %d", v, got)
						}
					})
					first.Complete(-1)
					r.Confirm("other")
				})
			}
			group.Wait()
		})
		first.Then(func(int) { callbacks = append(callbacks, 2) })
		r.Confirm("fork")
		r.Confirm("fork")
		first.Then(func(got int) {
			if got != firstValue {
				t.Fatalf("late result %d, want %d", got, firstValue)
			}
			callbacks = append(callbacks, 4)
		})
		order := []int{1, 2}
		for i, n := range concurrent {
			if n != 1 {
				t.Fatalf("subscriber %d called %d times", i, n)
			}
			order = append(order, 3)
		}
		order = append(order, 4)
		if !slices.Equal(events, want) || !slices.Equal(callbacks, order) || len(r.ends) != 0 || r.draining || !r.published {
			t.Fatalf("consumption/notification %v, want %v; callbacks %v", events, want, callbacks)
		}
	})
}

// An older matching observation and newer decoys bracket the target.
// Vary inclusion order independently of installation order.
func TestRapidLeaseSelection(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		at := time.Unix(50, 0)
		session := rapid.SampledFrom([]string{"base", "fork"}).Draw(t, "session")
		mode := rapid.SampledFrom([]string{"direct", "sending", "restored", "retired", "other"}).Draw(t, "mode")
		kind := rapid.SampledFrom([]int{supervisepure.RelayInput, supervisepure.InterruptedInput, supervisepure.WakeInput, supervisepure.UnknownInput}).Draw(t, "input")
		relay := rapid.SampledFrom([]string{"id", "other"}).Draw(t, "evidence")
		held := rapid.Bool().Draw(t, "held")
		continuing := rapid.Bool().Draw(t, "continuing")
		r := Sending("base", at)
		switch mode {
		case "direct":
			r.Bind(session, true)
			r.Confirm(session)
		case "restored":
			r.Bind(session, false)
			r.restored = true
		}
		var obs Observations[string]
		order := []string{"old", "target", "wrong machine", "wrong receiver", "wrong relay"}
		if rapid.Bool().Draw(t, "reverse") {
			slices.Reverse(order)
		}
		for _, name := range order {
			item, machine, id, stamp := r, "node", "id", at
			if name != "target" {
				item = Sending("base", at)
				receiver := session
				stamp = at.Add(time.Second)
				switch name {
				case "old":
					stamp = at.Add(-time.Second)
				case "wrong machine":
					machine = "other"
				case "wrong receiver":
					receiver = "foreign"
				case "wrong relay":
					id = "unrelated"
				}
				item.Bind(receiver, true)
				item.Confirm(receiver)
			}
			if held && id == "id" {
				item.HoldForWake()
			}
			obs.Include(name, item, machine, id, stamp)
		}
		var calls, discards, notifications []string
		reads, reconnects := 0, 0
		read := func(machine string) (string, int) {
			if machine != "node" {
				t.Fatalf("read machine %s", machine)
			}
			reads++
			if kind == supervisepure.WakeInput {
				return "", kind
			}
			if kind == supervisepure.UnknownInput {
				if reads == 1 {
					return "", kind
				}
				return relay, supervisepure.RelayInput
			}
			return relay, kind
		}
		var observed uint64
		if held {
			observed = 1
		}
		take := func(base, name string, g uint64, interrupted bool) string {
			if base != "base" || g != observed || interrupted != (kind == supervisepure.InterruptedInput) {
				t.Fatalf("wrong take %s/%s/%d interrupted=%v", base, name, g, interrupted)
			}
			calls = append(calls, name)
			return name
		}
		discard := func(base, name string, g uint64) {
			if base != "base" || g != 1 {
				t.Fatalf("wrong discard %s/%s/%d", base, name, g)
			}
			discards = append(discards, name)
		}
		reconnect := func(base, name string) {
			reconnects++
			if base != "base" || name != "target" {
				t.Fatalf("wrong reconnect %s/%s", base, name)
			}
		}
		value, wait := ResolveEnd(obs, "node", session, "base", sameLeaseMachine, read, take, discard, reconnect, at, continuing)
		unknown := kind == supervisepure.UnknownInput
		match := relay == "id"
		if kind == supervisepure.WakeInput {
			match = held
		}
		candidate := match
		if unknown {
			candidate = mode != "direct" && mode != "restored"
		}
		waiting := candidate && mode != "direct"
		if (wait != nil) != waiting || reads != 1 || (reconnects == 1) != (waiting && mode == "restored") || reconnects > 1 {
			t.Fatalf("waiting=%v reads=%d reconnects=%d", wait != nil, reads, reconnects)
		}
		slices.Sort(discards)
		var dropped []string
		if held && kind == supervisepure.RelayInput && !match {
			dropped = []string{"old", "target"}
		}
		if !slices.Equal(discards, dropped) {
			t.Fatalf("discarded %v, want %v", discards, dropped)
		}
		if waiting {
			if value != "" || len(calls) != 0 || len(r.ends) != 1 {
				t.Fatal("end not parked on target")
			}
			end := r.ends[0]
			if end.session != session || end.verified == unknown || end.retain != (continuing && kind != supervisepure.InterruptedInput) {
				t.Fatalf("wrong pending end %+v", end)
			}
			wait.Then(func(v string) { notifications = append(notifications, v) })
			if mode == "retired" {
				var retired Retirements
				retired.Commit(map[*Receipt]bool{r: true})
				retired.AfterCommit(func() { notifications = append(notifications, "committed") })
				retired.Commit(nil)
				if len(notifications) != 0 {
					t.Fatal("notification under manager lock")
				}
				var mu sync.Mutex
				mu.Lock()
				retired.Unlock(&mu)
			} else {
				receiver := session
				if mode == "other" {
					receiver = "foreign"
				}
				r.Bind(receiver, true)
				r.Confirm(receiver)
			}
		}
		var taken, notified []string
		result := ""
		if candidate && match && mode != "other" && mode != "retired" {
			taken = []string{"target"}
			result = "target"
		}
		if waiting {
			notified = []string{result}
			if mode == "retired" {
				notified = append(notified, "committed")
			}
			result = ""
		}
		if value != result || !slices.Equal(calls, taken) || !slices.Equal(notifications, notified) {
			t.Fatalf("got %q takes=%v notifications=%q, want %q %v %q", value, calls, notifications, result, taken, notified)
		}
	})
}

func TestRapidStartupLeaseScope(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		cutoff := time.Unix(100, 0)
		age := rapid.IntRange(-1, 1).Draw(t, "offset")
		session := rapid.SampledFrom([]string{"base", "fork"}).Draw(t, "session")
		key := rapid.SampledFrom([]string{"base", "other"}).Draw(t, "key")
		machine := rapid.SampledFrom([]string{"node", "other"}).Draw(t, "machine")
		kind := rapid.SampledFrom([]int{supervisepure.StartupInput, supervisepure.InterruptedInput, supervisepure.WakeInput, supervisepure.OrdinaryInput, supervisepure.RelayInput}).Draw(t, "kind")
		continuing := rapid.Bool().Draw(t, "continuing")
		held := rapid.Bool().Draw(t, "held")
		r := Legacy("base")
		var obs Observations[int]
		var generation uint64
		if held {
			r.HoldForWake()
			generation = 1
		}
		obs.Include(1, r, "node", "", cutoff.Add(time.Duration(age)))
		reads, takes, drops := 0, 0, 0
		read := func(string) (string, int) {
			reads++
			if kind == supervisepure.RelayInput {
				return "unrelated", kind
			}
			return "", kind
		}
		take := func(base string, h int, g uint64, interrupt bool) bool {
			takes++
			if base != "base" || h != 1 || g != generation || interrupt != (kind == supervisepure.InterruptedInput) {
				t.Fatalf("wrong startup take %q %d %d %v", base, h, g, interrupt)
			}
			return true
		}
		discard := func(base string, h int, g uint64) {
			drops++
			if base != "base" || h != 1 || g != 1 {
				t.Fatal("wrong discard")
			}
		}
		result, wait := ResolveEnd(obs, machine, session, key, sameLeaseMachine, read, take, discard, nil, cutoff, continuing)
		local := machine == "node" && session == "base" && key == "base"
		opening := kind == supervisepure.StartupInput || kind == supervisepure.InterruptedInput
		want := local && ((!held && opening && age >= 0) || (held && kind == supervisepure.WakeInput))
		drop := local && held && (kind == supervisepure.OrdinaryInput || kind == supervisepure.RelayInput)
		if wait != nil || result != want || (takes == 1) != want || (drops == 1) != drop || (reads == 1) != local || takes > 1 || drops > 1 || reads > 1 {
			t.Fatalf("startup reads=%d takes=%d drops=%d, want local=%v take=%v drop=%v", reads, takes, drops, local, want, drop)
		}
	})
}

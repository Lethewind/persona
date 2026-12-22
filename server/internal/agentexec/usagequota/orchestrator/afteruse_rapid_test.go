package orchestrator_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/usagequota/orchestrator"
	"pgregory.net/rapid"
)

// independentQueueModel is the oracle for AfterUseQueue: a plain map with the
// historical queue semantics, implemented independently of the production
// TakeDue/QueueUse code under test.
type independentQueueModel struct {
	now   time.Time
	delay time.Duration
	off   bool
	queue map[string]time.Time
}

func newIndependentQueueModel(start time.Time) *independentQueueModel {
	return &independentQueueModel{now: start, delay: orchestrator.AgyAfterUseDelay, queue: map[string]time.Time{}}
}

func (m *independentQueueModel) queueUse(name string) bool {
	if m.off {
		return false
	}
	if _, ok := m.queue[name]; ok {
		return false
	}
	m.queue[name] = m.now.Add(m.delay)
	return true
}

func (m *independentQueueModel) take() (string, time.Duration, bool) {
	if len(m.queue) == 0 {
		return "", 0, false
	}
	var first string
	var due time.Time
	for name, d := range m.queue {
		if first == "" || d.Before(due) || d.Equal(due) && name < first {
			first, due = name, d
		}
	}
	if wait := due.Sub(m.now); wait > 0 {
		return "", wait, true
	}
	delete(m.queue, first)
	return first, 0, true
}

func (m *independentQueueModel) count() int { return len(m.queue) }

// TestRapidAfterUseQueueOracle drives the queue through random use/advance/take
// sequences and compares every observable result against the independent map
// model, including the earliest-due tie broken by launcher name.
func TestRapidAfterUseQueueOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
		q := orchestrator.NewAfterUseQueue()
		model := newIndependentQueueModel(start)
		q.SetOff(false)
		launchers := []string{"agy@work", "agy@home", "agy@spare", "agy@alpha"}
		steps := rapid.IntRange(1, 80).Draw(rt, "steps")
		for i := 0; i < steps; i++ {
			switch rapid.IntRange(0, 4).Draw(rt, "op") {
			case 0, 1, 2: // queue a use
				name := launchers[rapid.IntRange(0, len(launchers)-1).Draw(rt, "launcher")]
				got := q.QueueUse(name, model.now)
				want := model.queueUse(name)
				if got != want {
					rt.Fatalf("QueueUse(%s) at %v = %v, want %v", name, model.now, got, want)
				}
			case 3: // advance the virtual clock
				d := time.Duration(rapid.Int64Range(0, int64(3*time.Minute)).Draw(rt, "advance-ns"))
				model.now = model.now.Add(d)
			case 4: // take the earliest due entry
				gotName, gotWait, gotOK := q.TakeDue(model.now)
				wantName, wantWait, wantOK := model.take()
				if gotOK != wantOK || gotName != wantName || gotWait != wantWait {
					rt.Fatalf("TakeDue at %v = (%q,%v,%v), want (%q,%v,%v); queued=%v",
						model.now, gotName, gotWait, gotOK, wantName, wantWait, wantOK, model.queue)
				}
				if gotCount := q.QueuedCount(); gotCount != model.count() {
					rt.Fatalf("QueuedCount = %d, want %d", gotCount, model.count())
				}
			}
			if gotCount := q.QueuedCount(); gotCount != model.count() {
				rt.Fatalf("after step %d QueuedCount = %d, want %d", i, gotCount, model.count())
			}
		}
		// Drain everything at a far-future time and compare the full ordered
		// drain against the model's earliest-due/name ordering.
		far := model.now.Add(24 * time.Hour)
		model.now = far
		var gotDrain, wantDrain []string
		for {
			name, _, ok := q.TakeDue(far)
			if !ok {
				break
			}
			gotDrain = append(gotDrain, name)
		}
		for {
			name, _, ok := model.take()
			if !ok {
				break
			}
			wantDrain = append(wantDrain, name)
		}
		if len(gotDrain) != len(wantDrain) {
			rt.Fatalf("drain %v vs %v", gotDrain, wantDrain)
		}
		for i := range gotDrain {
			if gotDrain[i] != wantDrain[i] {
				rt.Fatalf("drain order %v vs %v", gotDrain, wantDrain)
			}
		}
	})
}

// dueOracle is the independent specification of AfterUseDue: a successful read
// opens the gate at start+gap (because next = start+minInterval and the gate is
// next+gap-minInterval), a failed read at start+errorBackoff, and a never-read
// account is always due.
func dueOracle(next time.Time, failed bool, now time.Time) bool {
	if next.IsZero() {
		return true
	}
	if failed {
		return !now.Before(next)
	}
	return !now.Before(next.Add(orchestrator.AgyAfterUseGap - orchestrator.AgyMinInterval))
}

// TestRapidAfterUseThrottleOracle checks the pure throttle predicate against
// the independent arithmetic model over random instants, with explicit exact
// boundary cases around both gate openings.
func TestRapidAfterUseThrottleOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
		failed := rapid.Bool().Draw(rt, "failed")
		var next time.Time
		switch rapid.IntRange(0, 2).Draw(rt, "next-kind") {
		case 0:
			next = time.Time{} // never read
		case 1:
			next = start
		default:
			next = start.Add(time.Duration(rapid.Int64Range(-2, 40).Draw(rt, "next-offset-min")) * time.Minute)
		}
		gate := next
		if !next.IsZero() && !failed {
			gate = next.Add(orchestrator.AgyAfterUseGap - orchestrator.AgyMinInterval)
		}
		// Cover the exact gate instant and neighbours explicitly.
		offset := rapid.Int64Range(-3, 3).Draw(rt, "now-offset-sec")
		now := gate.Add(time.Duration(offset) * time.Second)
		if rapid.Bool().Draw(rt, "exact-boundary") {
			now = gate
		}
		got := orchestrator.AfterUseDue(next, failed, now)
		want := dueOracle(next, failed, now)
		if got != want {
			rt.Fatalf("AfterUseDue(next=%v,failed=%v,now=%v) = %v, want %v (gate=%v)", next, failed, now, got, want, gate)
		}
	})
}

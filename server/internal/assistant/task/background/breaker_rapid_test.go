package background

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/prompts"
	"pgregory.net/rapid"
)

// Keep each trace inside the first backoff window. Every successful reset
// starts a new window; a repeated denial only changes the authorization epoch.
type modelTurn struct {
	receipt                  *supervisequeue.Receipt
	queued, denied, progress bool
	stamp                    uint64
}

type breakerModel struct {
	b                         Book
	now, auth, task           time.Time
	active                    *modelTurn
	parked                    []*modelTurn
	refs                      []RoundRef
	turnSeq, authSeq, taskSeq uint64
	noOps                     int
	authAlerted, taskAlerted  bool
}

func (m *breakerModel) start(r *modelTurn) {
	m.active = r
	m.turnSeq++
	if r.stamp == 0 {
		r.stamp = m.turnSeq
	}
	m.refs = append(m.refs, m.b.RoundRef())
}

func (m *breakerModel) Deliver(t *rapid.T) {
	r := &modelTurn{receipt: new(supervisequeue.Receipt), queued: rapid.Bool().Draw(t, "queued")}
	d := NewDelivery("bg", r.receipt, r.queued, func(time.Time) bool { return true }, nil)
	m.b.DeliverRound(m.now, map[string]Snapshot{"task": {}}, d)
	if m.active == nil || !r.queued {
		previous := m.active
		m.start(r)
		r = previous
	}
	if r != nil {
		m.parked = append(m.parked, r)
	}
}

func (m *breakerModel) Denied(t *rapid.T) {
	m.now = m.now.Add(time.Second)
	m.b.Denied(clockAt(m.now), "review", "bg", nil)
	m.authSeq++
	if m.active != nil {
		m.active.denied, m.active.stamp = true, m.turnSeq
	}
	if m.auth.IsZero() {
		m.auth = m.now.Add(30 * time.Minute)
		m.authAlerted = false
		if m.active != nil {
			m.taskAlerted = false
			m.task, m.taskSeq = m.auth, m.turnSeq
		}
	}
}

func (m *breakerModel) Progress(t *rapid.T) {
	if len(m.refs) > 0 && rapid.Bool().Draw(t, "late") {
		i := rapid.IntRange(0, len(m.refs)-1).Draw(t, "dispatch")
		m.b.Progress(m.refs[i], "task_review", "task")
		if i+1 != len(m.refs) || m.active == nil {
			return
		}
	} else {
		m.b.Progress(m.b.RoundRef(), "task_review", "task")
	}
	if m.active != nil {
		if m.active.denied {
			return
		}
		m.active.progress, m.active.stamp = true, m.turnSeq
	}
	m.auth, m.task, m.taskSeq, m.noOps = time.Time{}, time.Time{}, 0, 0
	m.authAlerted, m.taskAlerted = false, false
}

func (m *breakerModel) End(t *rapid.T) {
	r := m.active
	if len(m.parked) > 0 && (r == nil || rapid.Bool().Draw(t, "parked")) {
		i := rapid.IntRange(0, len(m.parked)-1).Draw(t, "ended")
		r = m.parked[i]
		m.parked = slices.Delete(m.parked, i, i+1)
	} else if r != nil {
		m.active = nil
	} else {
		return
	}
	interrupted := rapid.Bool().Draw(t, "interrupted")
	m.b.TurnEnded(m.now, testHost{}, "bg", r.receipt, interrupted)
	if m.active == nil {
		for i, p := range m.parked {
			if p.queued {
				m.parked = slices.Delete(m.parked, i, i+1)
				m.start(p)
				break
			}
		}
	}
	if interrupted || r.stamp < m.taskSeq {
		return
	}
	if r.progress && !r.denied {
		m.task, m.taskSeq, m.noOps = time.Time{}, 0, 0
		m.taskAlerted = false
		return
	}
	m.taskSeq = r.stamp
	m.noOps++
	if (r.denied || m.noOps >= 2) && m.task.IsZero() {
		m.task = m.now.Add(30 * time.Minute)
		m.taskAlerted = false
	}
}

func (m *breakerModel) FollowUp(t *rapid.T) {
	d := m.b.DecideWake(m.now, "bg", "task", SignalAllStopped, "main", false, nil)
	if m.auth.IsZero() && m.task.IsZero() {
		if d.To() != "bg" || d.Fallback() != nil {
			t.Fatalf("blocked after recovery: %+v", d)
		}
	} else if m.authAlerted || m.auth.IsZero() && m.taskAlerted {
		until := m.auth
		if m.task.After(until) {
			until = m.task
		}
		if d.To() != "" || d.Fallback() != nil || !d.HeldUntil().Equal(until) {
			t.Fatalf("repeated fallback or lost deadline: %+v, want held until %v", d, until)
		}
	} else {
		kind := prompts.BreakerAuth
		if m.auth.IsZero() {
			kind = prompts.BreakerAllStopped
		}
		if d.To() != "main" || d.Fallback() == nil || d.Fallback().Kind() != kind {
			t.Fatalf("missing %s fallback: %+v", kind, d)
		}
		m.authAlerted = !m.auth.IsZero()
		m.taskAlerted = !m.task.IsZero() || m.noOps > 0
	}
}

func (m *breakerModel) Check(t *rapid.T) {
	br := &m.b.rounds.breaker
	if br.turnSeq != m.turnSeq || br.authSeq != m.authSeq || !br.authUntil.Equal(m.auth) || br.authAlerted != m.authAlerted ||
		(br.active == nil) != (m.active == nil) || br.active != nil && br.active.delivery.receipt != m.active.receipt || len(br.waiting) != len(m.parked) {
		t.Fatalf("wrong takeover or auth state: turn=%d epoch=%d until=%v, want %d/%d/%v", br.turnSeq, br.authSeq, br.authUntil, m.turnSeq, m.authSeq, m.auth)
	}
	st := br.byTodo["task"]
	if (st == nil) != (m.noOps == 0 && m.task.IsZero()) || st != nil && (st.turnSeq != m.taskSeq || st.noOps != m.noOps || !st.trippedUntil.Equal(m.task) || st.alerted != m.taskAlerted) {
		t.Fatalf("task %+v, want turn=%d noOps=%d until=%v", st, m.taskSeq, m.noOps, m.task)
	}
	until := m.auth
	if m.task.After(until) {
		until = m.task
	}
	d := m.b.DecideWake(m.now, "bg", "task", SignalAllStopped, "main", true, nil)
	want := ""
	if until.IsZero() {
		want = "bg"
	}
	if d.Fallback() != nil || !d.HeldUntil().Equal(until) || d.To() != want {
		t.Fatalf("independent review %+v, deadline %v", d, until)
	}
}

func TestRapidBreakerTakeover(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		m := breakerModel{now: time.Unix(100, 0)}
		m.Deliver(t)
		t.Repeat(rapid.StateMachineActions(&m))
	})
}

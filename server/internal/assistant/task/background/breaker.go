package background

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisepure"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Circuit breaker and backoff for the background supervisor (#12650).
//
// If a background supervisor round hits assistant_denied / missing assistant authorization, or completes consecutive
// rounds on the same task's all_stopped signal with zero supervision progress (no task_review, agent_send,
// supervision_finish, or task state change), the manager stops re-waking it every few minutes: it backs off
// exponentially, falls back once to the main conversation with a clear note, and suppresses further background wakes
// during the backoff window so it cannot spin indefinitely or spam approval prompts.

const (
	// NoOpMax is how many consecutive no-op rounds trip the breaker.
	NoOpMax = 2
	// BreakerBase and BreakerMax bound the exponential backoff after tripping.
	BreakerBase = 30 * time.Minute
	BreakerMax  = 2 * time.Hour
)

// RoundRef is where the breaker stood when a tool call started. A round can start and end during the call, and a denial
// can also occur entirely within one idle period, so the open round alone does not tell.
type RoundRef struct {
	active  *activeRound
	turnSeq uint64
	authSeq uint64
}

// activeRound is one delivered supervision round being evaluated.
type activeRound struct {
	seq        uint64
	turnSeq    uint64
	authSeq    uint64
	delivery   Delivery
	allStopped map[string]Snapshot
	progressed bool
	authDenied bool
	deniedTool string
}

// breakerState is one to-do's all_stopped breaker state.
type breakerState struct {
	turnSeq      uint64
	noOps        int
	trips        int
	trippedUntil time.Time
	reason       string
	alerted      bool
}

// breaker is the in-memory breaker/backoff state.
type breaker struct {
	seq            uint64
	turnSeq        uint64
	authSeq        uint64
	active         *activeRound
	waiting        []*activeRound
	byTodo         map[string]*breakerState
	authTrips      int
	authUntil      time.Time
	authAlerted    bool
	lastDeniedTool string
	extraProbes    breakerreg.Registry
}

// TaskFact is the task state the finalize rule needs; the root converts its Todo.
type TaskFact struct {
	done           bool
	hasSupervision bool
	state          string
	reviews        int
	updatedAt      time.Time
}

// Host supplies the facts and logging the breaker rule cannot own.
type Host interface {
	TaskFact(id string) (TaskFact, bool)
	Logf(format string, args ...any)
}

// Fallback describes the one-time hand-off to the main conversation.
type Fallback struct {
	kind   string
	tool   string
	rounds int
	reason string
}

// Kind is prompts.BreakerAuth or prompts.BreakerAllStopped.
func (f *Fallback) Kind() string { return f.kind }

// Tool is the denied tool for an auth breaker.
func (f *Fallback) Tool() string { return f.tool }

// Rounds is the no-progress round count for an all-stopped breaker.
func (f *Fallback) Rounds() int { return f.rounds }

// Reason is the all-stopped trip reason.
func (f *Fallback) Reason() string { return f.reason }

// WakeDecision is where a wake may go after the breaker.
type WakeDecision struct {
	to        string
	fallback  *Fallback
	heldUntil time.Time
}

// To is the destination; empty suppresses the wake.
func (d WakeDecision) To() string { return d.to }

// Fallback is the one-time main-conversation hand-off, or nil.
func (d WakeDecision) Fallback() *Fallback { return d.fallback }

// HeldUntil is when a held independent follow-up may be tried again, zero when it is not held.
func (d WakeDecision) HeldUntil() time.Time { return d.heldUntil }

func (br *breaker) ensureTask(id string) *breakerState {
	if br.byTodo == nil {
		br.byTodo = map[string]*breakerState{}
	}
	if br.byTodo[id] == nil {
		br.byTodo[id] = &breakerState{}
	}
	return br.byTodo[id]
}

func backoff(trips int) time.Duration {
	return supervisepure.BackgroundBreakerBackoff(trips, BreakerBase, BreakerMax)
}

// BreakerSnapshots returns the open breaker probes for the health endpoint.
func (b *Book) BreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	b.rounds.mu.Lock()
	var active []breakerreg.Snapshot
	if br := &b.rounds.breaker; !br.authUntil.IsZero() && now.Before(br.authUntil) {
		active = append(active, breakerreg.NewSnapshot("assistant.supervise_breaker", "auth", breakerreg.StateOpen, time.Time{}, cmp.Or(br.lastDeniedTool, "assistant_denied")))
	}
	for id, st := range b.rounds.breaker.byTodo {
		if st != nil && !st.trippedUntil.IsZero() && now.Before(st.trippedUntil) {
			active = append(active, breakerreg.NewSnapshot("assistant.supervise_breaker", "todo:"+id, breakerreg.StateOpen, time.Time{}, cmp.Or(st.reason, "repeated_noop")))
		}
	}
	b.rounds.mu.Unlock()
	return append(breakerreg.SummarizeClosed("assistant.supervise_breaker", active, breakerreg.DefaultMaxActive), b.rounds.breaker.extraProbes.Snapshots(now)...)
}

// RegisterProbe adds a named extra breaker probe (inbox).
func (b *Book) RegisterProbe(name string, probe breakerreg.Probe) {
	b.rounds.breaker.extraProbes.RegisterNamed(name, probe)
}

// RecheckActive probes the original receiver outside the rounds lock. An end
// arriving during the probe still has to match the original receipt.
func (b *Book) RecheckActive(ctx context.Context, now time.Time) {
	b.rounds.mu.Lock()
	round := b.rounds.breaker.active
	b.rounds.mu.Unlock()
	if round != nil && round.delivery.recheck != nil {
		round.delivery.recheck(ctx, now)
	}
}

// Snapshot is the task state a delivered all_stopped signal observed.
type Snapshot struct {
	key       string
	state     string
	reviewLen int
	done      bool
	updatedAt time.Time
}

// NewSnapshot builds the observed task state for a signal.
func NewSnapshot(key string, done bool, state string, reviewLen int, updatedAt time.Time) Snapshot {
	return Snapshot{key: key, done: done, state: state, reviewLen: reviewLen, updatedAt: updatedAt}
}

// SignalAllStopped is the signal kind whose no-op rounds the breaker counts.
const SignalAllStopped = "all_stopped"

// Delivery binds a round to its actual receiver and installation. The
// receipt is an identity here. Only the lease owner reads or changes it.
type Delivery struct {
	session string
	receipt *supervisequeue.Receipt
	queued  bool
	active  func(time.Time) bool
	recheck func(context.Context, time.Time)
}

// NewDelivery captures the immutable lease check and the receiver probe.
func NewDelivery(session string, receipt *supervisequeue.Receipt, queued bool, active func(time.Time) bool, recheck func(context.Context, time.Time)) Delivery {
	return Delivery{session: session, receipt: receipt, queued: queued, active: active, recheck: recheck}
}

// A queued delivery can start after a later direct delivery. Order task
// updates by activation, keeping the cutoff for any work already recorded.
func (br *breaker) activate(round *activeRound) {
	br.turnSeq++
	if round.turnSeq == 0 {
		round.turnSeq = br.turnSeq
	}
	br.active = round
}

// DeliverRound parks a queued input behind the running one. A new running
// input supersedes the active slot without proving the old round ended.
func (b *Book) DeliverRound(now time.Time, snapshots map[string]Snapshot, delivery Delivery) {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	br := &b.rounds.breaker
	br.seq++
	next := &activeRound{seq: br.seq, allStopped: snapshots, delivery: delivery}
	br.waiting = slices.DeleteFunc(br.waiting, func(r *activeRound) bool {
		return r.delivery.active == nil || !r.delivery.active(now)
	})
	if br.active == nil || !delivery.queued {
		previous := br.active
		br.activate(next)
		next = previous
	}
	if next != nil {
		br.waiting = append(br.waiting, next)
	}
}

// Denied records an assistant_denied on the active round and trips the auth breaker. It reads clock once it holds the
// lock: a denial that waited past the end of a window backs off again.
func (b *Book) Denied(clock func() time.Time, tool, session string, host Host) {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	br := &b.rounds.breaker
	br.authSeq++ // Even a denial inside the current window supersedes earlier dispatches.
	now := clock()
	if br.active != nil {
		br.active.turnSeq = br.turnSeq
		br.active.authDenied = true
		br.active.deniedTool = tool
	}
	if !br.authUntil.IsZero() && now.Before(br.authUntil) {
		return
	}
	br.authTrips++
	until := now.Add(backoff(br.authTrips))
	br.authUntil, br.authAlerted, br.lastDeniedTool = until, false, tool
	if br.active != nil {
		for todoID := range br.active.allStopped {
			st := br.ensureTask(todoID)
			st.turnSeq = br.active.turnSeq
			st.trips++
			st.trippedUntil, st.reason, st.alerted = until, "assistant_denied", false
		}
	}
	if host != nil {
		host.Logf("supervise: background supervisor hit assistant_denied on %s (session %s); backing off for %s", tool, session, backoff(br.authTrips))
	}
}

// RoundRef is where the breaker stands now; a caller takes it before it runs the tool.
func (b *Book) RoundRef() RoundRef {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	br := &b.rounds.breaker
	return RoundRef{active: br.active, turnSeq: br.turnSeq, authSeq: br.authSeq}
}

// Progress records the receipt of a progress tool that started at ref, and clears the backoffs it answers. A receipt
// that arrives in another round, or after the round was denied, changes nothing; one that started before a denial
// keeps the authorization backoff.
func (b *Book) Progress(ref RoundRef, name, todoID string) {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	br := &b.rounds.breaker
	round := ref.active
	if br.active != round || br.turnSeq != ref.turnSeq || round != nil && round.authDenied {
		return
	}
	if name == "supervision_finish" {
		if round == nil {
			return
		}
		for id := range round.allStopped {
			delete(br.byTodo, id)
		}
	} else if todoID != "" {
		delete(br.byTodo, todoID)
	}
	if round != nil {
		round.progressed = true
		round.turnSeq = ref.turnSeq
		round.authSeq = ref.authSeq
	}
	br.clearAuth(ref.authSeq)
}

func (br *breaker) clearAuth(seq uint64) {
	if br.authSeq == seq {
		br.authTrips, br.authUntil, br.authAlerted, br.lastDeniedTool = 0, time.Time{}, false, ""
	}
}

// ResetTodo clears a to-do's breaker state. A review can finish after a denial: that round's original backoff is kept
// until the round is settled.
func (b *Book) ResetTodo(todoID string) {
	if todoID == "" {
		return
	}
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	br := &b.rounds.breaker
	if active := br.active; active != nil && active.authDenied {
		st := br.byTodo[todoID]
		if _, stopped := active.allStopped[todoID]; stopped && st != nil && st.reason == "assistant_denied" {
			return
		}
	}
	delete(br.byTodo, todoID)
}

// TurnEnded consumes only the matching installation. A caller without an
// observation can finish only the active session. Interruptions retire
// their round without adding a no-op to the breaker.
func (b *Book) TurnEnded(now time.Time, host Host, session string, receipt *supervisequeue.Receipt, interrupted bool) {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	br := &b.rounds.breaker
	round := br.active
	if receipt == nil && (round == nil || round.delivery.session != session) {
		return
	}
	if receipt != nil && (round == nil || round.delivery.receipt != receipt) {
		i := slices.IndexFunc(br.waiting, func(r *activeRound) bool { return r.delivery.receipt == receipt })
		if i < 0 {
			return
		}
		round = br.waiting[i]
		br.waiting = slices.Delete(br.waiting, i, i+1)
	} else {
		br.active = nil
		i := slices.IndexFunc(br.waiting, func(r *activeRound) bool {
			d := r.delivery
			return d.queued && d.active != nil && d.active(now)
		})
		if i >= 0 {
			br.activate(br.waiting[i])
			br.waiting = slices.Delete(br.waiting, i, i+1)
		}
	}
	if !interrupted {
		br.settle(round, now, host)
	}
}

// DecideWake returns where a signal for the background supervisor may go. An independent follow-up waits out the
// backoff instead of falling back to the main conversation, and leaves that one fallback unspent.
func (b *Book) DecideWake(now time.Time, currentTo, todoID, kind, main string, independent bool, host Host) WakeDecision {
	b.rounds.mu.Lock()
	defer b.rounds.mu.Unlock()
	br := &b.rounds.breaker
	if independent {
		until := br.authUntil
		if st := br.byTodo[todoID]; kind == SignalAllStopped && st != nil && st.trippedUntil.After(until) {
			until = st.trippedUntil
		}
		if now.Before(until) {
			return WakeDecision{heldUntil: until}
		}
	}
	if !br.authUntil.IsZero() && now.Before(br.authUntil) {
		if !br.authAlerted && main != "" {
			br.authAlerted = true
			if st := br.byTodo[todoID]; st != nil {
				st.alerted = true
			}
			if host != nil {
				host.Logf("supervise: background supervisor auth breaker open; falling back task %s (%s) once to main conversation", todoID, kind)
			}
			return WakeDecision{to: main, fallback: &Fallback{kind: prompts.BreakerAuth, tool: cmp.Or(br.lastDeniedTool, "assistant tool")}}
		}
		if host != nil {
			host.Logf("supervise: background supervisor auth breaker open until %s; suppressing %s for task %s", br.authUntil.Format(time.RFC3339), kind, todoID)
		}
		return WakeDecision{to: ""}
	}
	if kind == SignalAllStopped {
		if st := br.byTodo[todoID]; st != nil && !st.trippedUntil.IsZero() && now.Before(st.trippedUntil) {
			if !st.alerted && main != "" {
				st.alerted = true
				if host != nil {
					host.Logf("supervise: background supervisor all_stopped breaker open for task %s (%s); falling back once to main conversation", todoID, st.reason)
				}
				return WakeDecision{to: main, fallback: &Fallback{kind: prompts.BreakerAllStopped, rounds: st.noOps, reason: st.reason}}
			}
			if host != nil {
				host.Logf("supervise: background supervisor all_stopped breaker open for task %s until %s; suppressing wake", todoID, st.trippedUntil.Format(time.RFC3339))
			}
			return WakeDecision{to: ""}
		}
	}
	return WakeDecision{to: currentTo}
}

// settle evaluates a detached round while the rounds lock is held.
func (br *breaker) settle(active *activeRound, now time.Time, host Host) {
	if active.progressed && !active.authDenied {
		br.clearAuth(active.authSeq)
	}
	for todoID, snap := range active.allStopped {
		// A late end must neither clear nor charge a later round's backoff.
		if st := br.byTodo[todoID]; st != nil && st.turnSeq > active.turnSeq {
			continue
		}
		if !active.authDenied && (active.progressed || taskProgressed(host, todoID, snap)) {
			delete(br.byTodo, todoID)
			continue
		}
		st := br.ensureTask(todoID)
		st.turnSeq = active.turnSeq
		st.noOps++
		if !active.authDenied && st.noOps < NoOpMax {
			continue
		}
		if !st.trippedUntil.IsZero() && now.Before(st.trippedUntil) {
			continue
		}
		st.trips++
		st.trippedUntil = now.Add(backoff(st.trips))
		st.alerted = false
		if active.authDenied {
			st.reason = "assistant_denied"
		} else {
			st.reason = "repeated_noop"
		}
		if host != nil {
			host.Logf("supervise: background supervisor circuit breaker tripped for task %s (%s after %d no-op round(s)); backing off for %s",
				todoID, st.reason, st.noOps, backoff(st.trips))
		}
	}
}

func taskProgressed(host Host, id string, snap Snapshot) bool {
	if host == nil {
		return true
	}
	t, ok := host.TaskFact(id)
	if !ok || t.done || !t.hasSupervision {
		return true
	}
	if t.reviews != snap.reviewLen || t.state != snap.state {
		return true
	}
	return !snap.updatedAt.IsZero() && t.updatedAt.After(snap.updatedAt)
}

// NewTaskFact builds the task fact the breaker rule reads.
func NewTaskFact(done, hasSupervision bool, state string, reviews int, updatedAt time.Time) TaskFact {
	return TaskFact{done: done, hasSupervision: hasSupervision, state: state, reviews: reviews, updatedAt: updatedAt}
}

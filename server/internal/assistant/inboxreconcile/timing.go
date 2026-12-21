package inboxreconcile

import (
	"context"
	"crypto/rand"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// Stages belongs to the live item and is accessed under the inbox lock. It is
// neither serialized nor reconstructed from status, configured waits or source timestamps.
type Stages struct {
	syntheticArrival              bool
	last                          string
	triage, sorted, queued, ready time.Time
	turn                          *Timing
}

// Unobserved discards local clocks on rollback or a legacy arrival inferred from UpdatedAt.
func (s *Stages) Unobserved(last string) { *s = Stages{last: last, syntheticArrival: true} }

func (s *Stages) forVersion(last string) {
	if s.last != last {
		*s = Stages{last: last}
	}
}

func (s *Stages) Triaged(last string, start time.Time) {
	s.forVersion(last)
	s.triage, s.sorted = start, time.Now()
}

func (s *Stages) Queue(last string, held bool) {
	s.forVersion(last)
	s.queued, s.ready, s.turn = time.Now(), time.Time{}, nil
	if !held {
		s.ready = s.queued
	}
}

func (s *Stages) Released(last string) {
	if last == s.last && !s.queued.IsZero() && s.ready.IsZero() {
		s.ready = time.Now()
	}
}

// Begin freezes this version before the prompt leaves the inbox lock. A second
// delivery on the same version must not inherit the first delivery's queue.
func (s *Stages) Begin(last, arrivedOf string, arrived time.Time, turn string, seq int) *Timing {
	s.forVersion(last)
	t := &Timing{turn: turn, seq: seq, preparing: time.Now()}
	if last != "" && arrivedOf == last && !s.syntheticArrival {
		t.arrival = arrived
	}
	if s.turn == nil && last != "" {
		t.triage, t.sorted, t.queued, t.ready = s.triage, s.sorted, s.queued, s.ready
	}
	s.turn = t
	return t
}

// ForWrite is called only for a newly assigned suggestion version, before a
// conclusion can retire the turn. Older rows may have no in-process observation.
func (s *Stages) ForWrite(last, turn string, version int, own bool) *Timing {
	if !own {
		return nil
	}
	t := s.turn
	if t != nil && t.turn == turn {
		// The session index owns late pages. Do not retain a tool map on a saved row.
		s.turn = nil
		s.queued, s.ready, s.sorted, s.triage = time.Time{}, time.Time{}, time.Time{}, time.Time{}
	}
	if last == "" || turn == "" || s.last != last || t == nil || t.turn != turn || t.seq+1 != version {
		return &Timing{}
	}
	return t
}

type Timing struct {
	mu                       sync.Mutex
	turn                     string
	seq                      int
	arrival, triage, sorted  time.Time
	queued, ready, preparing time.Time
	dispatch, returned       time.Time
	route                    string
	mounts                   time.Duration
	stream                   streamTiming
	saved                    bool
	reported                 bool
}

type timingKey struct{}

// Dispatch surrounds the start/reuse decision and outbound call, including
// fallback. It can overlap the runtime's turn, so the two are never added.
func (t *Timing) Dispatch(ctx context.Context) context.Context {
	if t == nil {
		return ctx
	}
	t.mu.Lock()
	t.dispatch = time.Now()
	t.mu.Unlock()
	return context.WithValue(ctx, timingKey{}, t)
}

func ObserveMounts(ctx context.Context, start time.Time) {
	if t, ok := ctx.Value(timingKey{}).(*Timing); ok && ctx.Err() == nil {
		t.mu.Lock()
		t.mounts += time.Since(start)
		t.mu.Unlock()
	}
}

// Sessions indexes only the latest outbound turn per session. No transcript,
// tool inputs, outputs, names or log callbacks are retained.
type Sessions struct {
	mu     sync.Mutex
	active map[[2]string]*Timing
}

func (r *Sessions) Sent(ctx context.Context, t *Timing, machine, session string, reuse bool, err error) {
	if t == nil || ctx.Err() != nil || err != nil || machine == "" || session == "" || t.turn == "" {
		return
	}
	t.mu.Lock()
	t.returned = time.Now()
	t.route = "start"
	if reuse {
		t.route = "reuse"
	}
	t.mu.Unlock()
	key := [2]string{machine, session}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil {
		r.active = make(map[[2]string]*Timing)
	}
	if prev := r.active[key]; prev != nil && prev.preparing.After(t.preparing) {
		return
	}
	if len(r.active) >= 512 && r.active[key] == nil {
		var oldest [2]string
		for k, v := range r.active {
			if r.active[oldest] == nil || v.preparing.Before(r.active[oldest].preparing) {
				oldest = k
			}
		}
		delete(r.active, oldest)
	}
	r.active[key] = t
}

func elapsed(a, b time.Time) string {
	if a.IsZero() || b.IsZero() || b.Before(a) {
		return "unknown"
	}
	return strconv.FormatInt(b.Sub(a).Milliseconds(), 10)
}

// Saved runs after persistence, outside the inbox lock. A failed row that
// concurrent changes prevented from rolling back is still not a measured save.
func (t *Timing) Saved(start, write, now time.Time, failed bool, logf func(string, ...any)) {
	if t == nil || failed {
		return
	}
	t.mu.Lock()
	if t.saved || now.IsZero() {
		t.mu.Unlock()
		return
	}
	t.saved = true
	route, mounts := "unknown", "unknown"
	if t.route != "" {
		route = t.route
	}
	if t.mounts > 0 {
		mounts = strconv.FormatInt(t.mounts.Milliseconds(), 10)
	}
	stages := fmt.Sprintf("route=%s arrival_to_triage_ms=%s triage_ms=%s triage_to_queue_ms=%s debounce_ms=%s queue_ms=%s context_ms=%s start_or_reuse_ms=%s mcp_mounts_ms=%s dispatch_to_suggest_ms=%s suggest_to_write_ms=%s write_ms=%s arrival_to_saved_ms=%s",
		route, elapsed(t.arrival, t.triage), elapsed(t.triage, t.sorted), elapsed(t.sorted, t.queued),
		elapsed(t.queued, t.ready), elapsed(t.ready, t.preparing), elapsed(t.preparing, t.dispatch), elapsed(t.dispatch, t.returned), mounts,
		elapsed(t.dispatch, start), elapsed(start, write), elapsed(write, now), elapsed(t.arrival, now))
	t.reported = t.stream.complete
	// Emit runtime measurements once, only after a matching endpoint.
	stream := streamTiming{}
	if t.reported {
		stream = t.stream
	}
	line := stages + " " + stream.fields()
	t.mu.Unlock()
	logf("inbox_timing event=saved %s", line)
}

// WriteReceipt is local to a synchronous single-row save. A nil failure map
// alone cannot distinguish a stored row from a skipped or memory-only write.
type WriteReceipt struct {
	sample                    *Timing
	version                   int
	suggested, writing, saved time.Time
	matched                   bool
}

func (t *Timing) Writing(version int, suggested time.Time) *WriteReceipt {
	if t == nil {
		return nil
	}
	return &WriteReceipt{sample: t, version: version, suggested: suggested, writing: time.Now()}
}

func (r *WriteReceipt) Snapshot(version int, valid bool) {
	if r != nil {
		r.matched = valid && version == r.version
	}
}

func (r *WriteReceipt) Confirm(failed bool) {
	if r != nil && r.matched && !failed {
		r.saved = time.Now()
	}
}

func (r *WriteReceipt) Report(undone bool, logf func(string, ...any)) {
	if r != nil {
		r.sample.Saved(r.suggested, r.writing, r.saved, undone, logf)
	}
}

// Attempt prepares a note delivery without superseding a live suggestion.
type Attempt struct {
	before, next Stages
	sample       *Timing
}

// Prepare takes a value copy while the caller holds the inbox lock. Closed
// items can send a final notice without starting another processing turn.
func (s Stages) Prepare(last, arrivedOf string, arrived time.Time, open bool, seq int) (Attempt, string) {
	a := Attempt{before: s, next: s}
	var turn string
	if open {
		turn = rand.Text()
		a.sample = a.next.Begin(last, arrivedOf, arrived, turn, seq)
	}
	return a, turn
}

// Commit runs under the same lock as the caller's session and version checks.
// Once dispatch starts, an ambiguous transport error cannot safely undo it.
func (a *Attempt) Commit(ctx context.Context, live *Stages) bool {
	if ctx.Err() != nil || *live != a.before {
		return false
	}
	*live = a.next
	return true
}

func (a *Attempt) Sample() *Timing { return a.sample }

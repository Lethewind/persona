package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// DefaultHandoverHoldBudget is the maximum total traffic-hold budget during a Manager hot handover.
	DefaultHandoverHoldBudget = 15 * time.Second
	// MaxHandoverHoldBudget clamps any caller-requested hold_ms to 15s.
	MaxHandoverHoldBudget = 15 * time.Second
	// MaxHandoverWaiters caps concurrent held requests per manager to prevent unbounded memory growth.
	MaxHandoverWaiters = 1024
	// RetryAfterHandoverOverflow is the HTTP Retry-After header value (seconds) returned on hold overflow 503s.
	RetryAfterHandoverOverflow = "2"
)

var (
	// ErrHandoverHoldOverflow reports that the per-manager handover hold queue reached MaxHandoverWaiters.
	ErrHandoverHoldOverflow = errors.New("bus: handover hold queue full")
	// ErrHandoverHoldTimeout reports that the bounded 15s handover hold expired before Confirm or Abort.
	ErrHandoverHoldTimeout = errors.New("bus: handover hold timed out")
	// ErrHandoverAborted reports that the handover hold was closed or aborted (e.g. hub stopping).
	ErrHandoverAborted = errors.New("bus: handover hold closed")
	// ErrHandoverStaleEpoch reports that an incoming handover or hello carried a regressed writer epoch.
	ErrHandoverStaleEpoch = errors.New("bus: stale handover writer epoch")
)

// HotHandoverEnabled reports whether PERSONA_MANAGER_HOT_HANDOVER is enabled (default off).
func HotHandoverEnabled() bool { return assistantwire.HotHandoverEnabled() }

// HandoverOutcome describes why HandoverHold.Wait / WaitTurn returned without error.
type HandoverOutcome struct{ name string }

var (
	// HandoverOutcomePass indicates no handover hold was active; proceed immediately.
	HandoverOutcomePass = HandoverOutcome{name: "pass"}
	// HandoverOutcomeConfirmed indicates the request waited out the hold and was FIFO-replayed after Confirm.
	HandoverOutcomeConfirmed = HandoverOutcome{name: "confirmed"}
	// HandoverOutcomeAborted indicates the handover aborted and the request resumed in FIFO order on the parent.
	HandoverOutcomeAborted = HandoverOutcome{name: "aborted"}
)

func (o HandoverOutcome) String() string    { return o.name }
func (o HandoverOutcome) IsPass() bool      { return o.name == HandoverOutcomePass.name }
func (o HandoverOutcome) IsConfirmed() bool { return o.name == HandoverOutcomeConfirmed.name }
func (o HandoverOutcome) IsAborted() bool   { return o.name == HandoverOutcomeAborted.name }

// HandoverHoldStats is a point-in-time snapshot of a manager's handover hold state and counters.
type HandoverHoldStats struct {
	active          bool
	epoch           int64
	expectedNext    int64
	highWriterEpoch int64
	waiters         int
	heldTotal       int64
	replayedTotal   int64
	overflowTotal   int64
	timeoutTotal    int64
	confirmedTotal  int64
	abortedTotal    int64
	deadline        time.Time
}

func (s HandoverHoldStats) Active() bool           { return s.active }
func (s HandoverHoldStats) Epoch() int64           { return s.epoch }
func (s HandoverHoldStats) ExpectedNext() int64    { return s.expectedNext }
func (s HandoverHoldStats) HighWriterEpoch() int64 { return s.highWriterEpoch }
func (s HandoverHoldStats) Waiters() int           { return s.waiters }
func (s HandoverHoldStats) HeldTotal() int64       { return s.heldTotal }
func (s HandoverHoldStats) ReplayedTotal() int64   { return s.replayedTotal }
func (s HandoverHoldStats) OverflowTotal() int64   { return s.overflowTotal }
func (s HandoverHoldStats) TimeoutTotal() int64    { return s.timeoutTotal }
func (s HandoverHoldStats) ConfirmedTotal() int64  { return s.confirmedTotal }
func (s HandoverHoldStats) AbortedTotal() int64    { return s.abortedTotal }
func (s HandoverHoldStats) Deadline() time.Time    { return s.deadline }

type holdRelease struct {
	outcome HandoverOutcome
	prev    <-chan struct{}
	mine    chan struct{}
	err     error
}

type holdWaiter struct {
	ch       chan holdRelease
	released bool
}

type managerHold struct {
	active          bool
	generation      uint64
	fromEpoch       int64
	expectedNext    int64
	highWriterEpoch int64
	deadline        time.Time
	timer           *time.Timer
	onTimeout       func()
	waiters         []*holdWaiter
}

// HandoverHold manages per-manager bounded 15s zero-503 traffic holds, writer-epoch fencing,
// and strict FIFO request replay across Manager hot handovers. Zero value is ready to use.
type HandoverHold struct {
	mu             sync.Mutex
	closed         bool
	byManager      map[string]*managerHold
	rpcMu          map[string]*sync.Mutex
	maxWaiters     int
	defaultBudget  time.Duration
	nowFn          func() time.Time
	heldTotal      int64
	replayedTotal  int64
	overflowTotal  int64
	timeoutTotal   int64
	confirmedTotal int64
	abortedTotal   int64
}

func (h *HandoverHold) rpcLock(manager string) *sync.Mutex {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.rpcMu == nil {
		h.rpcMu = make(map[string]*sync.Mutex)
	}
	mu := h.rpcMu[manager]
	if mu == nil {
		mu = &sync.Mutex{}
		h.rpcMu[manager] = mu
	}
	return mu
}

// SetLimits configures custom hold budget and waiter ceiling (primarily for tests).
func (h *HandoverHold) SetLimits(defaultBudget time.Duration, maxWaiters int) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.defaultBudget = defaultBudget
	h.maxWaiters = maxWaiters
	h.mu.Unlock()
}

// SetNowFunc overrides the wall clock used for deadline tracking in tests.
func (h *HandoverHold) SetNowFunc(fn func() time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.nowFn = fn
	h.mu.Unlock()
}

func (h *HandoverHold) nowLocked() time.Time {
	if h.nowFn != nil {
		return h.nowFn()
	}
	return time.Now()
}

func (h *HandoverHold) maxWaitersLocked() int {
	if h.maxWaiters > 0 {
		return h.maxWaiters
	}
	return MaxHandoverWaiters
}

func (h *HandoverHold) clampBudgetLocked(d time.Duration) time.Duration {
	def := h.defaultBudget
	if def <= 0 {
		def = DefaultHandoverHoldBudget
	}
	if d <= 0 {
		d = def
	}
	if d > MaxHandoverHoldBudget {
		d = MaxHandoverHoldBudget
	}
	return d
}

func (h *HandoverHold) entryLocked(manager string) *managerHold {
	if h.byManager == nil {
		h.byManager = make(map[string]*managerHold)
	}
	m := h.byManager[manager]
	if m == nil {
		m = &managerHold{}
		h.byManager[manager] = m
	}
	return m
}

// CheckWriterEpoch reports whether epoch is not behind manager's highest observed writer epoch.
// Zero epochs (N-1 managers) always pass.
func (h *HandoverHold) CheckWriterEpoch(manager string, epoch int64) (ok bool, high int64) {
	if h == nil || manager == "" || epoch <= 0 {
		return true, 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if m := h.byManager[manager]; m != nil {
		return epoch >= m.highWriterEpoch, m.highWriterEpoch
	}
	return true, 0
}

// SeedWriterEpoch monotonically raises manager's writer epoch high-water mark from durable storage.
func (h *HandoverHold) SeedWriterEpoch(manager string, epoch int64) {
	if h == nil || manager == "" || epoch <= 0 {
		return
	}
	h.mu.Lock()
	m := h.entryLocked(manager)
	if epoch > m.highWriterEpoch {
		m.highWriterEpoch = epoch
	}
	h.mu.Unlock()
}

// RecordWriterEpoch validates and monotonically advances manager's writer epoch high-water mark.
func (h *HandoverHold) RecordWriterEpoch(manager string, epoch int64) (ok bool, high int64) {
	if h == nil || manager == "" || epoch <= 0 {
		return true, 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.entryLocked(manager)
	if epoch < m.highWriterEpoch {
		return false, m.highWriterEpoch
	}
	if epoch > m.highWriterEpoch {
		m.highWriterEpoch = epoch
	}
	return true, m.highWriterEpoch
}

// Begin opens a bounded handover hold window for manager. When budget expires before Confirm or Abort,
// all held waiters fail with ErrHandoverHoldTimeout and optional onTimeout runs outside the lock.
// Re-entering Begin with the same fromEpoch while already active is idempotent and does NOT extend the deadline.
func (h *HandoverHold) Begin(manager string, fromEpoch, expectedNext int64, budget time.Duration, onTimeout func()) error {
	if h == nil || manager == "" {
		return nil
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return ErrHandoverAborted
	}
	m := h.entryLocked(manager)
	if fromEpoch > 0 && fromEpoch < m.highWriterEpoch {
		h.mu.Unlock()
		return ErrHandoverStaleEpoch
	}
	if m.active && ((fromEpoch > 0 && m.fromEpoch == fromEpoch) || (fromEpoch == 0 && m.fromEpoch == 0)) {
		if expectedNext > m.expectedNext {
			m.expectedNext = expectedNext
		}
		h.mu.Unlock()
		return nil
	}
	if fromEpoch > m.highWriterEpoch {
		m.highWriterEpoch = fromEpoch
	}
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	dur := h.clampBudgetLocked(budget)
	m.generation++
	gen := m.generation
	m.active = true
	m.fromEpoch = fromEpoch
	m.expectedNext = expectedNext
	m.deadline = h.nowLocked().Add(dur)
	m.onTimeout = onTimeout
	m.timer = time.AfterFunc(dur, func() { h.expire(manager, gen) })
	h.mu.Unlock()
	return nil
}

// AbortIfHigherEpoch aborts an active hold when a non-probation manager reconnects at an epoch strictly
// above the epoch that opened the hold (e.g. child TakeBack e+2 or post-confirm zombie reconnect e+1).
func (h *HandoverHold) AbortIfHigherEpoch(manager string, epoch int64) bool {
	if h == nil || manager == "" || epoch <= 0 {
		return false
	}
	h.mu.Lock()
	m := h.byManager[manager]
	if m == nil || !m.active || epoch <= m.fromEpoch || epoch < m.highWriterEpoch {
		h.mu.Unlock()
		return false
	}
	if epoch > m.highWriterEpoch {
		m.highWriterEpoch = epoch
	}
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.active = false
	m.onTimeout = nil
	waiters := m.waiters
	m.waiters = nil
	h.replayedTotal += int64(len(waiters))
	h.abortedTotal++
	for _, w := range waiters {
		w.released = true
	}
	h.mu.Unlock()
	releaseWaitersFIFO(waiters, HandoverOutcomeAborted)
	return true
}

// Confirm ends manager's active hold, advances the writer epoch watermark to newEpoch, and wakes all
// held waiters in strict FIFO order with HandoverOutcomeConfirmed.
func (h *HandoverHold) Confirm(manager string, newEpoch int64) error {
	return h.finish(manager, newEpoch, HandoverOutcomeConfirmed)
}

// Abort ends manager's active hold (e.g. after TakeBack), advances the writer epoch watermark to
// resumeEpoch, and wakes all held waiters in strict FIFO order with HandoverOutcomeAborted.
func (h *HandoverHold) Abort(manager string, resumeEpoch int64) error {
	return h.finish(manager, resumeEpoch, HandoverOutcomeAborted)
}

func (h *HandoverHold) finish(manager string, epoch int64, outcome HandoverOutcome) error {
	if h == nil || manager == "" {
		return nil
	}
	h.mu.Lock()
	m := h.entryLocked(manager)
	if epoch > 0 && epoch < m.highWriterEpoch {
		h.mu.Unlock()
		return ErrHandoverStaleEpoch
	}
	if epoch > m.highWriterEpoch {
		m.highWriterEpoch = epoch
	}
	if !m.active {
		h.mu.Unlock()
		return nil
	}
	if m.timer != nil {
		m.timer.Stop()
		m.timer = nil
	}
	m.active = false
	m.onTimeout = nil
	waiters := m.waiters
	m.waiters = nil
	h.replayedTotal += int64(len(waiters))
	if outcome.IsConfirmed() {
		h.confirmedTotal++
	} else {
		h.abortedTotal++
	}
	for _, w := range waiters {
		w.released = true
	}
	h.mu.Unlock()
	releaseWaitersFIFO(waiters, outcome)
	return nil
}

func (h *HandoverHold) expire(manager string, gen uint64) {
	h.mu.Lock()
	m := h.byManager[manager]
	if m == nil || !m.active || m.generation != gen {
		h.mu.Unlock()
		return
	}
	m.active = false
	m.timer = nil
	cb := m.onTimeout
	m.onTimeout = nil
	waiters := m.waiters
	m.waiters = nil
	h.timeoutTotal += int64(len(waiters))
	for _, w := range waiters {
		w.released = true
	}
	h.mu.Unlock()
	for _, w := range waiters {
		w.ch <- holdRelease{err: ErrHandoverHoldTimeout}
	}
	if cb != nil {
		cb()
	}
}

// Close permanently closes h, stops every active hold timer, and wakes all waiting callers immediately.
func (h *HandoverHold) Close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.closed = true
	var all []*holdWaiter
	for _, m := range h.byManager {
		if m.timer != nil {
			m.timer.Stop()
			m.timer = nil
		}
		m.active = false
		m.onTimeout = nil
		for _, w := range m.waiters {
			w.released = true
			all = append(all, w)
		}
		m.waiters = nil
	}
	h.mu.Unlock()
	for _, w := range all {
		w.ch <- holdRelease{err: ErrHandoverAborted}
	}
}

func releaseWaitersFIFO(waiters []*holdWaiter, outcome HandoverOutcome) {
	var prev <-chan struct{}
	for _, w := range waiters {
		mine := make(chan struct{})
		w.ch <- holdRelease{outcome: outcome, prev: prev, mine: mine}
		prev = mine
	}
}

// IsHolding reports whether manager currently has an active handover hold window.
func (h *HandoverHold) IsHolding(manager string) bool {
	if h == nil || manager == "" {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.byManager[manager]
	return !h.closed && m != nil && m.active
}

// Remaining returns the remaining duration on manager's active hold window, or 0 when inactive.
func (h *HandoverHold) Remaining(manager string) time.Duration {
	if h == nil || manager == "" {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.byManager[manager]
	if h.closed || m == nil || !m.active {
		return 0
	}
	rem := m.deadline.Sub(h.nowLocked())
	if rem < 0 {
		return 0
	}
	return rem
}

// Wait blocks while manager is in an active handover hold and releases in strict FIFO order.
func (h *HandoverHold) Wait(ctx context.Context, manager string) (HandoverOutcome, error) {
	outcome, done, err := h.WaitTurn(ctx, manager)
	if done != nil {
		done()
	}
	return outcome, err
}

func bridgeCancel(prev <-chan struct{}, mine chan struct{}) {
	if mine == nil {
		return
	}
	if prev == nil {
		close(mine)
		return
	}
	select {
	case <-prev:
		close(mine)
	default:
		go func() {
			<-prev
			close(mine)
		}()
	}
}

// WaitTurn blocks while manager is in an active handover hold and returns a FIFO turn release callback.
// Callers MUST invoke the returned release function right after dispatching onto the target bus connection
// so the next queued waiter proceeds immediately in strict FIFO order with zero extra goroutines on the happy path.
func (h *HandoverHold) WaitTurn(ctx context.Context, manager string) (HandoverOutcome, func(), error) {
	noop := func() {}
	if h == nil || manager == "" {
		return HandoverOutcomePass, noop, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	h.mu.Lock()
	m := h.byManager[manager]
	if h.closed || m == nil || !m.active {
		h.mu.Unlock()
		return HandoverOutcomePass, noop, nil
	}
	if len(m.waiters) >= h.maxWaitersLocked() {
		h.overflowTotal++
		h.mu.Unlock()
		return HandoverOutcome{}, noop, ErrHandoverHoldOverflow
	}
	w := &holdWaiter{ch: make(chan holdRelease, 1)}
	m.waiters = append(m.waiters, w)
	h.heldTotal++
	h.mu.Unlock()

	var rel holdRelease
	select {
	case rel = <-w.ch:
	case <-ctx.Done():
		// Remove w from m.waiters if not already released; if Confirm/Abort already took it,
		// bridge rel.prev -> rel.mine so subsequent FIFO waiters neither stall nor leapfrog earlier waiters.
		h.mu.Lock()
		released := w.released
		if !released {
			w.released = true
			removeWaiterLocked(m, w)
		}
		h.mu.Unlock()
		if released {
			rel = <-w.ch
			bridgeCancel(rel.prev, rel.mine)
		}
		return HandoverOutcome{}, noop, ctx.Err()
	}

	if rel.err != nil {
		if rel.mine != nil {
			close(rel.mine)
		}
		return HandoverOutcome{}, noop, rel.err
	}
	var once sync.Once
	releaseMine := func() {
		once.Do(func() {
			if rel.mine != nil {
				close(rel.mine)
			}
		})
	}
	if rel.prev != nil {
		select {
		case <-rel.prev:
		case <-ctx.Done():
			once.Do(func() { bridgeCancel(rel.prev, rel.mine) })
			return HandoverOutcome{}, noop, ctx.Err()
		}
	}
	if err := ctx.Err(); err != nil {
		releaseMine()
		return HandoverOutcome{}, noop, err
	}
	return rel.outcome, releaseMine, nil
}

func removeWaiterLocked(m *managerHold, target *holdWaiter) {
	for i, w := range m.waiters {
		if w == target {
			copy(m.waiters[i:], m.waiters[i+1:])
			m.waiters[len(m.waiters)-1] = nil
			m.waiters = m.waiters[:len(m.waiters)-1]
			return
		}
	}
}

// Stats returns a point-in-time snapshot of handover hold metrics for manager.
func (h *HandoverHold) Stats(manager string) HandoverHoldStats {
	if h == nil {
		return HandoverHoldStats{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	st := HandoverHoldStats{
		heldTotal:      h.heldTotal,
		replayedTotal:  h.replayedTotal,
		overflowTotal:  h.overflowTotal,
		timeoutTotal:   h.timeoutTotal,
		confirmedTotal: h.confirmedTotal,
		abortedTotal:   h.abortedTotal,
	}
	if m := h.byManager[manager]; m != nil {
		st.active = m.active
		st.epoch = m.fromEpoch
		st.expectedNext = m.expectedNext
		st.highWriterEpoch = m.highWriterEpoch
		st.waiters = len(m.waiters)
		st.deadline = m.deadline
	}
	return st
}

func (h *HandoverHold) validateConfirm(id string, epoch int64, promotingProbation bool) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	m := h.byManager[id]
	if m == nil {
		return nil
	}
	if epoch < m.highWriterEpoch {
		return &rpc.Error{Code: CodeStaleConnection, Message: fmt.Sprintf("stale writer epoch %d < %d", epoch, m.highWriterEpoch)}
	}
	if m.active {
		if m.expectedNext > 0 && epoch < m.expectedNext {
			return &rpc.Error{Code: CodeStaleConnection, Message: fmt.Sprintf("confirm writer epoch %d < expected_next %d", epoch, m.expectedNext)}
		}
		if promotingProbation && m.fromEpoch > 0 && epoch <= m.fromEpoch {
			return &rpc.Error{Code: CodeStaleConnection, Message: fmt.Sprintf("probation confirm writer epoch %d <= from_epoch %d", epoch, m.fromEpoch)}
		}
	}
	return nil
}

// HandleRPC executes a serialized manager.handover phase transition for manager id using caller-provided
// connection hooks (isCurrent, promote, dropProbation, bumpCurrentEpoch).
func (h *HandoverHold) HandleRPC(
	id string,
	p assistantwire.ManagerHandover,
	isCurrent func() bool,
	promote func(epoch int64) (onAfter func(), err error),
	dropProbation func(reason string),
	bumpCurrentEpoch func(epoch int64) error,
) (assistantwire.ManagerHandoverReply, error) {
	if !assistantwire.HotHandoverEnabled() {
		return assistantwire.ManagerHandoverReply{OK: false}, nil
	}
	if p.Epoch <= 0 {
		return assistantwire.ManagerHandoverReply{}, &rpc.Error{Code: CodeStaleConnection, Message: "handover requires positive writer epoch"}
	}
	mu := h.rpcLock(id)
	mu.Lock()
	defer mu.Unlock()
	switch {
	case p.Phase.IsBegin():
		if isCurrent != nil && !isCurrent() {
			return assistantwire.ManagerHandoverReply{}, &rpc.Error{Code: CodeStaleConnection, Message: "begin requires current manager connection"}
		}
		if err := h.Begin(id, p.Epoch, p.ExpectedNextEpoch, time.Duration(p.HoldMS)*time.Millisecond, func() {
			if dropProbation != nil {
				dropProbation("handover hold timed out")
			}
		}); err != nil {
			return assistantwire.ManagerHandoverReply{}, &rpc.Error{Code: CodeStaleConnection, Message: err.Error()}
		}
		return assistantwire.ManagerHandoverReply{OK: true, Held: true, Epoch: p.Epoch}, nil
	case p.Phase.IsConfirmed():
		promoting := isCurrent != nil && !isCurrent()
		if err := h.validateConfirm(id, p.Epoch, promoting); err != nil {
			return assistantwire.ManagerHandoverReply{}, err
		}
		var onAfter func()
		if promote != nil {
			var err error
			if onAfter, err = promote(p.Epoch); err != nil {
				return assistantwire.ManagerHandoverReply{}, err
			}
		}
		if err := h.Confirm(id, p.Epoch); err != nil {
			return assistantwire.ManagerHandoverReply{}, &rpc.Error{Code: CodeStaleConnection, Message: err.Error()}
		}
		if onAfter != nil {
			onAfter()
		}
		return assistantwire.ManagerHandoverReply{OK: true, Epoch: p.Epoch}, nil
	case p.Phase.IsAborted():
		if isCurrent != nil && !isCurrent() {
			return assistantwire.ManagerHandoverReply{}, &rpc.Error{Code: CodeStaleConnection, Message: "abort requires current manager connection"}
		}
		if ok, high := h.CheckWriterEpoch(id, p.Epoch); !ok {
			return assistantwire.ManagerHandoverReply{}, &rpc.Error{Code: CodeStaleConnection, Message: fmt.Sprintf("stale writer epoch %d < %d", p.Epoch, high)}
		}
		if bumpCurrentEpoch != nil {
			if err := bumpCurrentEpoch(p.Epoch); err != nil {
				return assistantwire.ManagerHandoverReply{}, err
			}
		}
		if dropProbation != nil {
			dropProbation("handover aborted")
		}
		if err := h.Abort(id, p.Epoch); err != nil {
			return assistantwire.ManagerHandoverReply{}, &rpc.Error{Code: CodeStaleConnection, Message: err.Error()}
		}
		return assistantwire.ManagerHandoverReply{OK: true, Epoch: p.Epoch}, nil
	default:
		return assistantwire.ManagerHandoverReply{}, &rpc.Error{Code: CodeInvalidParams, Message: "invalid handover phase"}
	}
}

// SyncWriterEpoch reads or monotonically persists writer_epoch via store callbacks while seeding h's in-memory watermark.
func (h *HandoverHold) SyncWriterEpoch(
	ctx context.Context,
	id string,
	epoch int64,
	persist bool,
	timeout time.Duration,
	beginOrDefer func(func()) bool,
	end func(),
	readFn func(context.Context, string) (int64, error),
	syncFn func(context.Context, string, int64) (int64, bool, error),
) (int64, bool) {
	if readFn == nil || syncFn == nil || !beginOrDefer(nil) {
		return 0, true
	}
	defer end()
	lctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	if persist && epoch > 0 {
		high, ok, err := syncFn(lctx, id, epoch)
		if err != nil {
			return 0, true
		}
		h.SeedWriterEpoch(id, high)
		return high, ok
	}
	high, err := readFn(lctx, id)
	if err != nil {
		return 0, true
	}
	h.SeedWriterEpoch(id, high)
	return high, epoch <= 0 || epoch >= high
}

// ClassifyHandoverHoldError reports whether err is a client cancel (when !send) or queue overflow requiring Retry-After.
func ClassifyHandoverHoldError(ctxErr, holdErr error, send bool) (retryAfter string, clientCanceled bool) {
	if errors.Is(holdErr, ErrHandoverHoldOverflow) {
		return RetryAfterHandoverOverflow, false
	}
	if !send && errors.Is(ctxErr, context.Canceled) {
		return "", true
	}
	return "", false
}

// ValidateProbationHello enforces positive writer epoch, strictly > current epoch, and >= existing probation epoch.
func ValidateProbationHello(writerEpoch, currentEpoch, existingProbEpoch int64) error {
	if writerEpoch <= 0 {
		return &rpc.Error{Code: CodeStaleConnection, Message: "probation hello requires positive writer epoch"}
	}
	if currentEpoch > 0 && writerEpoch <= currentEpoch {
		return &rpc.Error{Code: CodeStaleConnection, Message: fmt.Sprintf("probation writer epoch %d <= current %d", writerEpoch, currentEpoch)}
	}
	if existingProbEpoch > 0 && writerEpoch < existingProbEpoch {
		return &rpc.Error{Code: CodeStaleConnection, Message: fmt.Sprintf("stale probation writer epoch %d < %d", writerEpoch, existingProbEpoch)}
	}
	return nil
}

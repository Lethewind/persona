package taskapp

import (
	"cmp"
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/softfail"
)

// ResolveTaskSession resolves a stored session id on one machine, falling back to a full machine list
// so proto.Session.Aliases are followed when a placeholder row moved to its companion row.
func ResolveTaskSession(
	ctx context.Context,
	machine, id string,
	lookup func(context.Context, string, string) (proto.Session, bool),
	listFn func(context.Context, string) ([]proto.Session, error),
) (proto.Session, string, bool) {
	if c, ok := lookup(ctx, machine, id); ok {
		return c, c.SessionID, true
	}
	if list, err := listFn(ctx, machine); err == nil {
		if c, ok := FindListedSession(list, id); ok {
			return c, c.SessionID, true
		}
	}
	return proto.Session{}, id, false
}

// ShouldLogClosedTurn deduplicates ignored-turn diagnostic logs under a bounded map cap.
func ShouldLogClosedTurn[K comparable](seen *map[K]struct{}, key K, capLimit int) bool {
	if *seen == nil {
		*seen = make(map[K]struct{})
	}
	if _, ok := (*seen)[key]; ok {
		return false
	}
	if len(*seen) >= capLimit {
		clear(*seen)
	}
	(*seen)[key] = struct{}{}
	return true
}

// NewlyLinkedAgent returns the first active candidate session not present in prev.
func NewlyLinkedAgent(prev [][2]string, candidates []proto.Session) (proto.Session, bool) {
	seen := make(map[[2]string]bool, len(prev))
	for _, p := range prev {
		seen[p] = true
	}
	for _, c := range candidates {
		if !seen[[2]string{c.MachineID, c.SessionID}] {
			return c, true
		}
	}
	return proto.Session{}, false
}

// EnsureSoftFailTracker lazily initializes and returns the atomic softfail.Tracker slot.
func EnsureSoftFailTracker(slot *atomic.Pointer[softfail.Tracker]) *softfail.Tracker {
	if tr := slot.Load(); tr != nil {
		return tr
	}
	slot.CompareAndSwap(nil, softfail.New())
	return slot.Load()
}

// SoftFailSuppressesRetry reports whether softfail already suppresses auto-retry for c, or triggers
// suppression on a protocol error observation.
func SoftFailSuppressesRetry(tr *softfail.Tracker, c proto.Session, observe func(proto.Session) softfail.Result) bool {
	if tr.IsSuppressed(c.MachineID, c.SessionID) {
		return true
	}
	if c.Assistant || !softfail.IsProtocolError(c.TurnErrorCode, c.TurnErrorKind, c.TurnError) {
		return false
	}
	return observe(c).SuppressAutoLoop()
}

// TaskAgentsIn looks up active agent sessions across cached per-machine lists, fetching each machine once.
func TaskAgentsIn(
	ctx context.Context,
	active [][2]string,
	getCached func(string) ([]proto.Session, error, bool),
	setCached func(string, []proto.Session, error),
	fetch func(context.Context, string) ([]proto.Session, error),
) []proto.Session {
	var out []proto.Session
	for _, a := range active {
		list, err, ok := getCached(a[0])
		if !ok {
			list, err = fetch(ctx, a[0])
			setCached(a[0], list, err)
		}
		if err != nil {
			continue
		}
		if c, ok := FindListedSession(list, a[1]); ok {
			out = append(out, c)
		}
	}
	return out
}

// ReleaseReceiptOnly clears reserved from receipted[id] when it matches and reports whether it was cleared.
func ReleaseReceiptOnly(receipted map[string]time.Time, id string, reserved time.Time) bool {
	if !receipted[id].Equal(reserved) {
		return false
	}
	delete(receipted, id)
	return true
}

// AllActiveSessions collects listed sessions across all devices, ignoring unreachable machines.
func AllActiveSessions(ctx context.Context, machineIDs []string, listFn func(context.Context, string) ([]proto.Session, error)) []proto.Session {
	var out []proto.Session
	for _, id := range machineIDs {
		if list, err := listFn(ctx, id); err == nil {
			out = append(out, list...)
		}
	}
	return out
}

// SessionsReachedState retries listing sessions on one machine with exponential backoff, treating
// isNoDevice as a definite empty list rather than a transient reach failure.
func SessionsReachedState(
	ctx context.Context,
	attempts int,
	backoff time.Duration,
	listFn func(context.Context) ([]proto.Session, error),
	isNoDevice func(error) bool,
) (list []proto.Session, reached, gone bool) {
	for attempt := 0; ; attempt++ {
		list, err := listFn(ctx)
		if err == nil {
			return list, true, false
		}
		if isNoDevice != nil && isNoDevice(err) {
			return nil, true, true
		}
		if attempt+1 >= attempts || ctx.Err() != nil {
			return nil, false, false
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, false, false
		case <-timer.C:
		}
		backoff *= 2
	}
}

// TaskAgentsReached collects active agent sessions across distinct machines within one bounded timeout,
// verifying unlisted active agents before treating them as absent.
func TaskAgentsReached(
	ctx context.Context,
	maxWait time.Duration,
	activeAgents [][2]string,
	reachedState func(context.Context, string) ([]proto.Session, bool, bool),
	unlistedNotMissing func(context.Context, string, string) bool,
) (agents []proto.Session, reached bool) {
	ctx, cancel := context.WithTimeout(ctx, maxWait)
	defer cancel()
	reached = true
	lists, asked, gone := map[string][]proto.Session{}, map[string]bool{}, map[string]bool{}
	for _, a := range activeAgents {
		if asked[a[0]] {
			continue
		}
		asked[a[0]] = true
		list, ok, noDev := reachedState(ctx, a[0])
		if !ok {
			reached = false
			continue
		}
		if noDev {
			gone[a[0]] = true
			continue
		}
		lists[a[0]] = list
	}
	for _, a := range activeAgents {
		if c, ok := FindListedSession(lists[a[0]], a[1]); ok {
			agents = append(agents, c)
			continue
		}
		if !gone[a[0]] && reached && unlistedNotMissing(ctx, a[0], a[1]) {
			reached = false
		}
	}
	return agents, reached
}

// AnySessionWaiting reports whether any session in agents currently awaits owner input.
func AnySessionWaiting(agents []proto.Session) bool {
	for _, c := range agents {
		if c.State == proto.StateNeedsYou || c.PendingInteractions > 0 {
			return true
		}
	}
	return false
}

// UnheardPeersSettled verifies every non-proven-stopped peer session has a closed native turn end.
func UnheardPeersSettled(
	ctx context.Context,
	agents []proto.Session,
	provenStopped map[[2]string]bool,
	last proto.Session,
	machineFresh func(string) bool,
	lastTwoTurns func(context.Context, string, string) ([]proto.Item, []proto.Item, bool),
	turnErr func(proto.Session) string,
	noteOpen func(proto.Session),
	now time.Time,
) bool {
	for _, c := range agents {
		if c.MachineID == last.MachineID && c.SessionID == last.SessionID || provenStopped[[2]string{c.MachineID, c.SessionID}] {
			continue
		}
		if !machineFresh(c.MachineID) {
			return false
		}
		earlier, peerItems, peerRead := lastTwoTurns(ctx, c.MachineID, c.SessionID)
		errText := turnErr(c)
		if _, closed := UnheardPeerSettled(c, earlier, peerItems, peerRead, cmp.Or(strings.TrimSpace(c.TurnError), errText), now); !closed {
			if peerRead && noteOpen != nil {
				noteOpen(c)
			}
			return false
		}
	}
	return true
}

// ObserveTaskSoftFail builds a softfail observation for a task session and feeds it into tr.
func ObserveTaskSoftFail(
	tr *softfail.Tracker,
	sess proto.Session,
	isMain, isLeader, isReadonly bool,
	items []proto.Item,
	isErr, skipZero bool,
	reopenedAt *time.Time,
) softfail.Result {
	obs := softfail.SessionObservation(sess, isMain, isLeader, isReadonly, items, isErr)
	if skipZero {
		obs = obs.WithSkipZeroProgress(true)
	}
	if reopenedAt != nil {
		obs = obs.WithReopenedAt(*reopenedAt)
	}
	return tr.Observe(obs)
}

type settleTimerEntry struct {
	timer   *time.Timer
	endedAt time.Time
	fireAt  time.Time
	seq     uint64
}

// SettleTimers manages per-key delayed settlement timers with replacement, cancellation, and graceful stop/drain.
type SettleTimers[K comparable] struct {
	mu      sync.Mutex
	stopped bool
	seq     uint64
	timers  map[K]*settleTimerEntry
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// Arm schedules or replaces the timer for key to run fn after delay.
func (st *SettleTimers[K]) Arm(ctx context.Context, key K, endedAt, fireAt time.Time, delay time.Duration, fallbackCtx func() context.Context, fn func(context.Context, K)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.stopped {
		return
	}
	if st.timers == nil {
		st.timers = make(map[K]*settleTimerEntry)
	}
	if prev := st.timers[key]; prev != nil && prev.timer.Stop() {
		st.wg.Done()
	}
	st.scheduleLocked(ctx, key, endedAt, fireAt, delay, fallbackCtx, fn)
}

// Lookup returns the current pending timer metadata for key, if any.
func (st *SettleTimers[K]) Lookup(key K) (seq uint64, endedAt, fireAt time.Time, ok bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	cur := st.timers[key]
	if cur == nil || st.stopped {
		return 0, time.Time{}, time.Time{}, false
	}
	return cur.seq, cur.endedAt, cur.fireAt, true
}

// ReplaceEarlier replaces key's timer only when its sequence matches expectedSeq and fireAt is strictly earlier.
func (st *SettleTimers[K]) ReplaceEarlier(ctx context.Context, key K, expectedSeq uint64, endedAt, fireAt time.Time, delay time.Duration, fallbackCtx func() context.Context, fn func(context.Context, K)) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.stopped {
		return
	}
	cur := st.timers[key]
	if cur == nil || cur.seq != expectedSeq || !fireAt.Before(cur.fireAt) {
		return
	}
	if cur.timer.Stop() {
		st.wg.Done()
	}
	st.scheduleLocked(ctx, key, endedAt, fireAt, delay, fallbackCtx, fn)
}

func (st *SettleTimers[K]) scheduleLocked(ctx context.Context, key K, endedAt, fireAt time.Time, delay time.Duration, fallbackCtx func() context.Context, fn func(context.Context, K)) {
	if st.ctx == nil {
		st.ctx, st.cancel = context.WithCancel(context.Background())
	}
	settleCtx := st.ctx
	st.seq++
	seq := st.seq
	st.wg.Add(1)
	entry := &settleTimerEntry{endedAt: endedAt, fireAt: fireAt, seq: seq}
	entry.timer = time.AfterFunc(max(delay, 0), func() {
		defer st.wg.Done()
		st.run(ctx, settleCtx, key, seq, fallbackCtx, fn)
	})
	st.timers[key] = entry
}

func (st *SettleTimers[K]) run(ctx, settleCtx context.Context, key K, seq uint64, fallbackCtx func() context.Context, fn func(context.Context, K)) {
	st.mu.Lock()
	cur := st.timers[key]
	if st.stopped || cur == nil || cur.seq != seq {
		st.mu.Unlock()
		return
	}
	delete(st.timers, key)
	st.mu.Unlock()
	if ctx == nil && fallbackCtx != nil {
		ctx = fallbackCtx()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	if settleCtx != nil {
		stop := context.AfterFunc(settleCtx, cancel)
		defer stop()
	}
	if runCtx.Err() != nil {
		return
	}
	fn(runCtx, key)
}

// Cancel stops and removes any pending timer for key.
func (st *SettleTimers[K]) Cancel(key K) {
	st.mu.Lock()
	if cur := st.timers[key]; cur != nil {
		delete(st.timers, key)
		if cur.timer.Stop() {
			st.wg.Done()
		}
	}
	st.mu.Unlock()
}

// Stop cancels all pending and running settlement timers and waits for in-flight callbacks to drain.
func (st *SettleTimers[K]) Stop() {
	st.Disarm()
	st.Wait()
}

// Disarm stops the timers for good and ends the contexts of the callbacks under way, waiting for none: nothing is
// armed after it, so a later Wait misses none.
func (st *SettleTimers[K]) Disarm() {
	st.mu.Lock()
	st.stopped = true
	cancel := st.cancel
	for key, entry := range st.timers {
		delete(st.timers, key)
		if entry.timer.Stop() {
			st.wg.Done()
		}
	}
	st.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Wait waits for the callbacks under way once Disarm stopped the timers. Before Disarm it waits for none: a timer
// may still be armed then.
func (st *SettleTimers[K]) Wait() {
	st.mu.Lock()
	stopped := st.stopped
	st.mu.Unlock()
	if stopped {
		st.wg.Wait()
	}
}

// StoppableTimer runs a single debounced callback and stops/drains on shutdown without racing WaitGroup.Wait.
// Its lock is a leaf; its zero value is ready to use.
type StoppableTimer struct {
	mu      sync.Mutex
	tm      *time.Timer
	stopped bool
	wg      sync.WaitGroup
}

// Armed reports whether a pending timer is currently scheduled.
func (t *StoppableTimer) Armed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.tm != nil
}

// Arm schedules fn after d if no timer is currently pending and Stop has not been called.
func (t *StoppableTimer) Arm(d time.Duration, fn func()) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped || t.tm != nil {
		return false
	}
	t.armLocked(d, fn)
	return true
}

// Replace cancels any pending timer and schedules fn after d unless Stop has been called.
func (t *StoppableTimer) Replace(d time.Duration, fn func()) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return false
	}
	t.cancelLocked()
	t.armLocked(d, fn)
	return true
}

// Cancel disarms any pending timer without stopping future Arms.
func (t *StoppableTimer) Cancel() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cancelLocked()
}

// Stop disarms any pending timer and refuses all future Arms or Replaces, waiting for none.
func (t *StoppableTimer) Stop() {
	t.mu.Lock()
	t.stopped = true
	t.cancelLocked()
	t.mu.Unlock()
}

// Wait waits for any callback already started once Stop disarmed the timer. Before Stop it waits for none.
func (t *StoppableTimer) Wait() {
	t.mu.Lock()
	stopped := t.stopped
	t.mu.Unlock()
	if stopped {
		t.wg.Wait()
	}
}

func (t *StoppableTimer) cancelLocked() {
	if t.tm != nil {
		if t.tm.Stop() {
			t.wg.Done()
		}
		t.tm = nil
	}
}

func (t *StoppableTimer) armLocked(d time.Duration, fn func()) {
	t.wg.Add(1)
	var tm *time.Timer
	tm = time.AfterFunc(max(d, 0), func() {
		defer t.wg.Done()
		t.mu.Lock()
		if t.tm == tm {
			t.tm = nil
		}
		stopped := t.stopped
		t.mu.Unlock()
		if stopped {
			return
		}
		fn()
	})
	t.tm = tm
}

// TimerGroup tracks a set of stoppable one-shot timers sharing a cancellation context so Stop disarms every pending
// timer, cancels callbacks under way, and Wait drains them without racing Add against Wait. The zero value is ready.
type TimerGroup struct {
	mu      sync.Mutex
	stopped bool
	timers  map[*time.Timer]struct{}
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
}

// After schedules fn to run after d with a context derived from makeCtx and ended on Stop.
func (g *TimerGroup) After(d time.Duration, makeCtx func() (context.Context, func()), fn func(context.Context)) {
	g.mu.Lock()
	if g.stopped {
		g.mu.Unlock()
		return
	}
	if g.timers == nil {
		g.timers = map[*time.Timer]struct{}{}
	}
	if g.ctx == nil {
		g.ctx, g.cancel = context.WithCancel(context.Background())
	}
	groupCtx := g.ctx
	g.wg.Add(1)
	var tm *time.Timer
	tm = time.AfterFunc(max(d, 0), func() {
		defer g.wg.Done()
		g.mu.Lock()
		delete(g.timers, tm)
		stopped := g.stopped
		g.mu.Unlock()
		if stopped {
			return
		}
		ctx, cancel := makeCtx()
		defer cancel()
		stop := context.AfterFunc(groupCtx, cancel)
		defer stop()
		fn(ctx)
	})
	g.timers[tm] = struct{}{}
	g.mu.Unlock()
}

// Stop disarms every pending timer, cancels callbacks under way, and refuses future After calls.
func (g *TimerGroup) Stop() {
	g.mu.Lock()
	g.stopped = true
	cancel := g.cancel
	for tm := range g.timers {
		if tm.Stop() {
			delete(g.timers, tm)
			g.wg.Done()
		}
	}
	g.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Wait waits for callbacks already started once Stop disarmed the group. Before Stop it waits for none.
func (g *TimerGroup) Wait() {
	g.mu.Lock()
	stopped := g.stopped
	g.mu.Unlock()
	if stopped {
		g.wg.Wait()
	}
}

// SameOptionalTime compares two optional timestamps at microsecond precision.
func SameOptionalTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

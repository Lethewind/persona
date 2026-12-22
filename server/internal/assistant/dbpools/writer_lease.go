package dbpools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
	"golang.org/x/sync/singleflight"
)

// WriterLeaseSlowThreshold is half the renewal interval, bounded to keep lease delays visible.
func WriterLeaseSlowThreshold(ttl time.Duration) time.Duration {
	return min(max(ttl/6, 25*time.Millisecond), time.Second)
}

func writerLeasePoolName(role db.PoolRole) string {
	if role == db.PoolPrimary {
		return "primary"
	}
	return role.String()
}

// WriterLeaseDiag formats the failed phase or the slower measured phase of a lease operation.
func WriterLeaseDiag(timing *db.WriterLeaseTiming, err error, total time.Duration) string {
	var phase string
	var leaseErr *db.WriterLeaseError
	switch {
	case errors.As(err, &leaseErr):
		phase = leaseErr.Phase
		timing = &db.WriterLeaseTiming{PoolRole: leaseErr.PoolRole, AcquireDur: leaseErr.AcquireDur, ExecDur: leaseErr.ExecDur}
	case timing != nil && *timing != (db.WriterLeaseTiming{}):
		phase = db.WriterLeasePhasePoolAcquire
		if timing.ExecDur > timing.AcquireDur {
			phase = db.WriterLeasePhaseSQLExec
		}
	case errors.Is(err, db.ErrPoolSaturated):
		return fmt.Sprintf("phase=%s total=%s", db.WriterLeasePhasePoolAcquire, total.Round(time.Millisecond))
	default:
		return fmt.Sprintf("phase=unknown total=%s", total.Round(time.Millisecond))
	}
	return fmt.Sprintf("phase=%s pool=%s acquire=%s sql_exec=%s total=%s",
		phase, writerLeasePoolName(timing.PoolRole), timing.AcquireDur.Round(time.Millisecond),
		timing.ExecDur.Round(time.Millisecond), total.Round(time.Millisecond))
}

// AcquireWriterLease retries a lease acquisition until it succeeds or ctx is canceled.
func AcquireWriterLease(ctx context.Context, acquire func(context.Context, string, time.Duration) (*db.ManagerWriterLease, error), holder string, ttl, retry time.Duration, logf func(string, ...any)) (*db.ManagerWriterLease, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	slow := WriterLeaseSlowThreshold(ttl)
	loggedWait := false
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()
	for {
		var timing db.WriterLeaseTiming
		start := time.Now()
		lease, err := acquire(db.WithWriterLeaseTiming(ctx, &timing), holder, ttl)
		total := time.Since(start)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			logf("writer lease acquire failed (retrying, %s): %v", WriterLeaseDiag(&timing, err, total), err)
		case lease != nil:
			if total >= slow {
				logf("writer lease acquire slow (epoch %d, %s)", lease.Epoch, WriterLeaseDiag(&timing, nil, total))
			}
			return lease, nil
		default:
			if total >= slow {
				logf("writer lease acquire probe slow (%s)", WriterLeaseDiag(&timing, nil, total))
			}
			if !loggedWait {
				loggedWait = true
				logf("writer lease held by another active manager; waiting for release or expiry")
			}
		}
		if ticker == nil {
			ticker = time.NewTicker(retry)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

// WriterLeaseStopHold bounds how long a stopping manager keeps renewing its writer lease after its run ended. Its stop
// drains in-flight work, stops its machine connections and extensions and releases the lease last (assistant/main.go),
// and while it renews, no successor gets the lease by its expiry. Nothing bounds that stop as a whole: it waits for its
// background jobs without a deadline, and no supervisor ends it within the hold (a standalone manager's systemd unit
// leaves TimeoutStopSec at its 90 s default; the hub edge's slot switch does not kill an old hub's manager that outlives
// the hub). So the hold is not what keeps two managers from acting at once: when it runs out, or the lease is lost, the
// fence ends (WriterLeaseFence) and the stopping manager sends nothing more, a third of the TTL before a successor can
// acquire the lease.
const WriterLeaseStopHold = 30 * time.Second

// LeaseExtend extends a held writer lease by ttl: a *db.DB's RenewManagerWriterLease or ReclaimManagerWriterLease.
type LeaseExtend func(context.Context, *db.ManagerWriterLease, time.Duration) error

var (
	errWriterLeaseLapsed  = fmt.Errorf("%w: not renewed in time", db.ErrWriterLeaseLost)
	errWriterLeaseStopped = fmt.Errorf("%w: its renewal ended", db.ErrWriterLeaseLost)
)

// WriterLeaseFence says, as the context of a manager's outward sends (Context), whether the manager is still sure that it
// alone holds its writer lease. Only a renewal it timed itself makes it sure: one that succeeds, for two thirds of the TTL
// from when that renewal began, by this machine's monotonic clock and by its wall clock both. In the last third no other
// manager can acquire the lease yet, so a send under way sees its context end before another manager can send the same
// thing. Context checks both clocks each time, so a stretch that ran out while the machine was suspended, its clock was
// stepped or the timer was late ends at once. A lapse ends the current context, and a later renewal that succeeds opens a
// new one; the end of the renewal (stop, the stop hold ran out, the lease was lost) ends it for good. A nil fence is a
// manager without a writer lease: its context never ends.
//
// The lease's expiry is set by the database's clock. The fence assumes that clock keeps pace with this machine's: a
// database on another machine whose clock is stepped forward by more than a third of the TTL ends the lease early, before
// the fence can see it.
type WriterLeaseFence struct {
	mu        sync.Mutex
	ctx       context.Context
	cancel    context.CancelCauseFunc
	until     time.Time        // the end of the stretch it is sure for, by the monotonic clock
	wallUntil time.Time        // the same end by the wall clock
	lapse     *time.Timer      // ends ctx at the end of the stretch; nil before the first renewal
	ended     bool             // the renewal ended: no stretch follows
	wall      func() time.Time // the wall clock; nil: time.Now (tests step it)
}

// newWriterLeaseFence is a fence not yet sure: the renewal's first round makes it sure.
func newWriterLeaseFence() *WriterLeaseFence {
	f := &WriterLeaseFence{}
	f.ctx, f.cancel = context.WithCancelCause(context.Background())
	f.cancel(errWriterLeaseLapsed)
	return f
}

// Context ends when the manager can no longer be sure that it alone holds its writer lease; its cause wraps
// db.ErrWriterLeaseLost. Take it again for each send: after a lapse, a renewal that succeeds opens a new one.
func (f *WriterLeaseFence) Context() context.Context {
	if f == nil {
		return context.Background()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.sureLocked() {
		f.cancel(errWriterLeaseLapsed) // nothing when it has ended already
	}
	return f.ctx
}

// sureLocked: the stretch has run out by neither clock. The caller holds f.mu.
func (f *WriterLeaseFence) sureLocked() bool {
	now := time.Now()
	wall := now
	if f.wall != nil {
		wall = f.wall()
	}
	return now.Before(f.until) && wall.Round(0).Before(f.wallUntil)
}

func (f *WriterLeaseFence) lapsed() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.sureLocked() { // otherwise renewed meanwhile: the timer is armed again
		f.cancel(errWriterLeaseLapsed)
	}
}

// extend makes the fence sure for sure from from, when the renewal that succeeded began.
func (f *WriterLeaseFence) extend(from time.Time, sure time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended {
		return
	}
	if until := from.Add(sure); until.After(f.until) {
		f.until, f.wallUntil = until, from.Round(0).Add(sure)
	}
	if !f.sureLocked() { // a renewal slower than the stretch it gives
		return
	}
	if f.ctx.Err() != nil {
		f.ctx, f.cancel = context.WithCancelCause(context.Background())
	}
	left := min(time.Until(f.until), time.Until(f.wallUntil))
	if f.lapse == nil {
		f.lapse = time.AfterFunc(left, f.lapsed)
	} else {
		f.lapse.Reset(left)
	}
}

func (f *WriterLeaseFence) end(cause error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ended {
		return
	}
	f.ended = true
	if f.lapse != nil {
		f.lapse.Stop()
	}
	if f.ctx.Err() != nil { // lapsed before: its context says why it ended now
		f.ctx, f.cancel = context.WithCancelCause(context.Background())
	}
	f.cancel(cause)
}

// LeaseHandle holds the manager's active writer lease behind an atomic pointer so
// future handover reclaim (e->e+1) and take-back (e+1->e+2) can swap epoch/token in place
// without tearing down the renewal loop or wake guard (W5-1 Forward Hook #7).
type LeaseHandle struct {
	cur atomic.Pointer[db.ManagerWriterLease]
}

// NewLeaseHandle wraps lease (copied) in an atomic handle.
func NewLeaseHandle(lease *db.ManagerWriterLease) *LeaseHandle {
	h := &LeaseHandle{}
	h.UpdateLease(lease)
	return h
}

// UpdateLease replaces the handle's bound lease atomically (nil clears it).
func (h *LeaseHandle) UpdateLease(lease *db.ManagerWriterLease) {
	if h == nil {
		return
	}
	if lease == nil {
		h.cur.Store(nil)
		return
	}
	cp := *lease
	h.cur.Store(&cp)
}

// Current returns a copy of the currently bound lease, or nil.
func (h *LeaseHandle) Current() *db.ManagerWriterLease {
	if h == nil {
		return nil
	}
	l := h.cur.Load()
	if l == nil {
		return nil
	}
	cp := *l
	return &cp
}

// Epoch returns the current lease's monotonic epoch, or 0 when unset.
func (h *LeaseHandle) Epoch() int64 {
	if h == nil {
		return 0
	}
	if l := h.cur.Load(); l != nil {
		return l.Epoch
	}
	return 0
}

func sameLeaseBinding(a, b *db.ManagerWriterLease) bool {
	return a != nil && b != nil && a.Holder == b.Holder && a.Token == b.Token && a.Epoch == b.Epoch
}

// EnvWakeReverifyMode selects observe (default) vs enforce behavior on transient DB errors
// during sleep/wake synchronous lease re-verification. Confirmed ErrWriterLeaseLost always
// fences SideEffectGate and invokes onLost in both modes.
const EnvWakeReverifyMode = "PERSONA_WAKE_REVERIFY_MODE"

const (
	defaultWakeJumpThreshold = 5 * time.Second
	defaultWakeVerifyTimeout = 5 * time.Second
	wakeLogRateLimit         = time.Minute
)

// WakeReverifyMode controls how LeaseWakeGuard handles transient DB errors on wake re-verification.
type WakeReverifyMode struct{ name string }

var (
	WakeReverifyModeObserve = WakeReverifyMode{name: "observe"}
	WakeReverifyModeEnforce = WakeReverifyMode{name: "enforce"}
)

func (m WakeReverifyMode) String() string {
	if m.name == "" {
		return WakeReverifyModeObserve.name
	}
	return m.name
}

func (m WakeReverifyMode) IsEnforce() bool { return m.name == WakeReverifyModeEnforce.name }
func (m WakeReverifyMode) IsObserve() bool { return !m.IsEnforce() }

// ParseWakeReverifyMode enables enforce only on explicit case-insensitive "enforce"; all else observes.
func ParseWakeReverifyMode(raw string) WakeReverifyMode {
	if strings.EqualFold(strings.TrimSpace(raw), WakeReverifyModeEnforce.name) {
		return WakeReverifyModeEnforce
	}
	return WakeReverifyModeObserve
}

// WakeReverifyModeFromEnv reads PERSONA_WAKE_REVERIFY_MODE, defaulting to WakeReverifyModeObserve.
func WakeReverifyModeFromEnv() WakeReverifyMode {
	return ParseWakeReverifyMode(os.Getenv(EnvWakeReverifyMode))
}

// WakeGuardStats is a point-in-time snapshot of LeaseWakeGuard counters.
type WakeGuardStats struct {
	mode                 WakeReverifyMode
	verifiedTotal        int64
	lostTotal            int64
	transientErrorsTotal int64
	wakeTriggersTotal    int64
}

func (s WakeGuardStats) Mode() WakeReverifyMode      { return s.mode }
func (s WakeGuardStats) VerifiedTotal() int64        { return s.verifiedTotal }
func (s WakeGuardStats) LostTotal() int64            { return s.lostTotal }
func (s WakeGuardStats) TransientErrorsTotal() int64 { return s.transientErrorsTotal }
func (s WakeGuardStats) WakeTriggersTotal() int64    { return s.wakeTriggersTotal }

type wakeClockStamp struct {
	mono time.Time
	wall time.Time
}

type wakeClockFuncs struct {
	mono func() time.Time
	wall func() time.Time
}

// LeaseWakeGuard detects system sleep/wake (wall-clock jump > 5s, forward or backward) or monotonic stalls
// (>= ttl*2/3) via a lock-free atomic (monoBase, wallBase) snapshot and coalesces synchronous
// ReclaimManagerWriterLease checks across SideEffectGate.BeforePass, background renewal ticks, and bus.Client.OnWake.
type LeaseWakeGuard struct {
	handle         *LeaseHandle
	reclaim        LeaseExtend
	ttl            time.Duration
	jumpThreshold  time.Duration
	stallThreshold time.Duration
	verifyTimeout  time.Duration
	gate           *rpc.SideEffectGate
	fence          atomic.Pointer[WriterLeaseFence]
	paused         *atomic.Bool
	onLost         func()
	lostOnce       sync.Once
	logf           func(string, ...any)

	stamp      atomic.Pointer[wakeClockStamp]
	clocks     atomic.Pointer[wakeClockFuncs]
	sf         singleflight.Group
	lifeCtx    context.Context
	lifeCancel context.CancelFunc
	inflightWg sync.WaitGroup

	mu           sync.Mutex
	closed       bool
	modeOverride WakeReverifyMode
	hasMode      bool
	lastLogAt    time.Time
	retryBase    time.Duration

	verifiedTotal        atomic.Int64
	lostTotal            atomic.Int64
	transientErrorsTotal atomic.Int64
	wakeTriggersTotal    atomic.Int64
}

// NewLeaseWakeGuard creates a wake guard initialized to the current monotonic/wall clocks.
func NewLeaseWakeGuard(handle *LeaseHandle, reclaim LeaseExtend, ttl time.Duration, gate *rpc.SideEffectGate, onLost func(), logf func(string, ...any)) *LeaseWakeGuard {
	if ttl <= 0 {
		ttl = 15 * time.Second
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	g := &LeaseWakeGuard{
		handle:         handle,
		reclaim:        reclaim,
		ttl:            ttl,
		jumpThreshold:  defaultWakeJumpThreshold,
		stallThreshold: ttl - ttl/3,
		verifyTimeout:  defaultWakeVerifyTimeout,
		gate:           gate,
		onLost:         onLost,
		logf:           logf,
		lifeCtx:        lifeCtx,
		lifeCancel:     lifeCancel,
		retryBase:      50 * time.Millisecond,
	}
	g.NoteHealthy()
	return g
}

// Close cancels any in-flight wake verification and waits for it to finish so
// shutdown lease release / DB close never races with a detached singleflight reclaim.
func (g *LeaseWakeGuard) Close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.closed = true
	g.lifeCancel()
	g.mu.Unlock()
	g.inflightWg.Wait()
}

func (g *LeaseWakeGuard) setClocks(mono, wall func() time.Time) {
	if g == nil {
		return
	}
	g.clocks.Store(&wakeClockFuncs{mono: mono, wall: wall})
}

// SetMode pins observe/enforce mode on g, overriding PERSONA_WAKE_REVERIFY_MODE.
func (g *LeaseWakeGuard) SetMode(mode WakeReverifyMode) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.modeOverride = mode
	g.hasMode = true
	g.mu.Unlock()
}

// SetFence binds the WriterLeaseFence extended on successful wake re-verification and ended on lease loss.
func (g *LeaseWakeGuard) SetFence(f *WriterLeaseFence) {
	if g == nil {
		return
	}
	g.fence.Store(f)
}

// SetPaused binds an atomic pause flag checked before reclaiming or fencing during planned hot handover.
func (g *LeaseWakeGuard) SetPaused(p *atomic.Bool) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.paused = p
	g.mu.Unlock()
}

func (g *LeaseWakeGuard) isPaused() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	p := g.paused
	g.mu.Unlock()
	return p != nil && p.Load()
}

func (g *LeaseWakeGuard) mode() WakeReverifyMode {
	g.mu.Lock()
	override, has := g.modeOverride, g.hasMode
	g.mu.Unlock()
	if has {
		return override
	}
	return WakeReverifyModeFromEnv()
}

func (g *LeaseWakeGuard) readClocks() (time.Time, time.Time) {
	if cf := g.clocks.Load(); cf != nil {
		var mono time.Time
		if cf.mono != nil {
			mono = cf.mono()
		} else {
			mono = time.Now()
		}
		var wall time.Time
		if cf.wall != nil {
			wall = cf.wall().Round(0)
		} else {
			wall = mono.Round(0)
		}
		return mono, wall
	}
	now := time.Now()
	return now, now.Round(0)
}

func (g *LeaseWakeGuard) noteHealthyAt(mono, wall time.Time) {
	if g == nil {
		return
	}
	g.stamp.Store(&wakeClockStamp{mono: mono, wall: wall.Round(0)})
}

// NoteHealthy records a fresh healthy lease baseline for subsequent lock-free hot-path checks.
func (g *LeaseWakeGuard) NoteHealthy() {
	if g == nil {
		return
	}
	mono, wall := g.readClocks()
	g.noteHealthyAt(mono, wall)
}

// NeedsVerify checks the lock-free atomic clock snapshot for a forward/backward wall jump (> 5s)
// or monotonic stall (>= ttl*2/3).
func (g *LeaseWakeGuard) NeedsVerify() (bool, string) {
	if g == nil {
		return false, ""
	}
	prev := g.stamp.Load()
	if prev == nil {
		return false, ""
	}
	mono, wall := g.readClocks()
	monoElapsed := mono.Sub(prev.mono)
	wallElapsed := wall.Sub(prev.wall)
	if wallElapsed > monoElapsed && wallElapsed-monoElapsed > g.jumpThreshold {
		return true, "wall_jump"
	}
	if monoElapsed > wallElapsed && monoElapsed-wallElapsed > g.jumpThreshold {
		return true, "wall_jump_back"
	}
	if monoElapsed >= g.stallThreshold {
		return true, "mono_stall"
	}
	return false, ""
}

// BeforePass is the O(1) lock-free hot-path hook wired into rpc.SideEffectGate.SetBeforePass.
func (g *LeaseWakeGuard) BeforePass(ctx context.Context) error {
	if g == nil {
		return nil
	}
	need, reason := g.NeedsVerify()
	if !need {
		return nil
	}
	return g.VerifyNow(ctx, reason)
}

// VerifyNow coalesces synchronous ReclaimManagerWriterLease verification via singleflight on PoolLease.
func (g *LeaseWakeGuard) VerifyNow(ctx context.Context, reason string) error {
	if g == nil || g.reclaim == nil || g.handle == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	g.wakeTriggersTotal.Add(1)
	if g.mode().IsEnforce() {
		return g.verifyEnforce(ctx, reason)
	}
	return g.verifyOnceCoalesced(ctx, reason)
}

func (g *LeaseWakeGuard) verifyEnforce(ctx context.Context, reason string) error {
	backoff := g.retryBase
	if backoff <= 0 {
		backoff = 50 * time.Millisecond
	}
	maxBackoff := 500 * time.Millisecond
	for {
		err := g.verifyOnceCoalesced(ctx, reason)
		if err == nil || errors.Is(err, db.ErrWriterLeaseLost) || ctx.Err() != nil || g.lifeCtx.Err() != nil {
			return err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-g.lifeCtx.Done():
			timer.Stop()
			return g.lifeCtx.Err()
		case <-timer.C:
		}
		if backoff < maxBackoff {
			backoff = min(backoff*2, maxBackoff)
		}
	}
}

func (g *LeaseWakeGuard) verifyOnceCoalesced(ctx context.Context, reason string) error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return g.lifeCtx.Err()
	}
	g.inflightWg.Add(1)
	g.mu.Unlock()

	ch := g.sf.DoChan("wake-verify", func() (any, error) {
		const maxSwapRetries = 3
		for attempt := 0; attempt < maxSwapRetries; attempt++ {
			if g.isPaused() {
				return nil, nil
			}
			lease := g.handle.Current()
			if lease == nil {
				return nil, nil
			}
			timeout := g.verifyTimeout
			if timeout <= 0 {
				timeout = defaultWakeVerifyTimeout
			}
			callCtx, cancel := context.WithTimeout(db.WithRole(g.lifeCtx, db.PoolLease), timeout)
			startMono, startWall := g.readClocks()
			start := time.Now()
			err := g.reclaim(callCtx, lease, g.ttl)
			cancel()
			if g.lifeCtx.Err() != nil {
				return nil, g.lifeCtx.Err()
			}
			if g.isPaused() {
				return nil, nil
			}
			if err == nil {
				if !sameLeaseBinding(g.handle.Current(), lease) {
					continue
				}
				g.noteHealthyAt(startMono, startWall)
				g.verifiedTotal.Add(1)
				if f := g.fence.Load(); f != nil {
					f.extend(start, g.ttl-g.ttl/3)
				}
				return nil, nil
			}
			if errors.Is(err, db.ErrWriterLeaseLost) {
				if g.isPaused() {
					return nil, nil
				}
				cur := g.handle.Current()
				if !sameLeaseBinding(cur, lease) {
					if cur == nil {
						return nil, nil
					}
					// Binding swapped concurrently (e.g. handover take-back): re-verify new binding before NoteHealthy.
					continue
				}
				g.lostTotal.Add(1)
				g.logf("writer lease lost on wake re-verification (reason=%s, epoch=%d): fencing manager", reason, lease.Epoch)
				if g.gate != nil {
					g.gate.Fence("wake_reverify_lease_lost")
				}
				if f := g.fence.Load(); f != nil {
					f.end(err)
				}
				if g.onLost != nil {
					g.lostOnce.Do(g.onLost)
				}
				return nil, err
			}
			g.transientErrorsTotal.Add(1)
			if g.mode().IsObserve() {
				g.logTransientObserve(reason, lease.Epoch, err)
				return nil, nil
			}
			return nil, err
		}
		return nil, errors.New("writer lease wake re-verification: lease binding changed repeatedly")
	})

	resCh := make(chan singleflight.Result, 1)
	go func() {
		res := <-ch
		g.inflightWg.Done()
		resCh <- res
	}()

	select {
	case res := <-resCh:
		return res.Err
	case <-ctx.Done():
		return ctx.Err()
	case <-g.lifeCtx.Done():
		return g.lifeCtx.Err()
	}
}

func (g *LeaseWakeGuard) logTransientObserve(reason string, epoch int64, err error) {
	mono, _ := g.readClocks()
	g.mu.Lock()
	if !g.lastLogAt.IsZero() && mono.Sub(g.lastLogAt) < wakeLogRateLimit {
		g.mu.Unlock()
		return
	}
	g.lastLogAt = mono
	g.mu.Unlock()
	g.logf("writer lease wake re-verification [observe] transient failure (reason=%s, epoch=%d): %v", reason, epoch, err)
}

// Stats returns a point-in-time snapshot of wake guard counters.
func (g *LeaseWakeGuard) Stats() WakeGuardStats {
	if g == nil {
		return WakeGuardStats{mode: WakeReverifyModeFromEnv()}
	}
	return WakeGuardStats{
		mode:                 g.mode(),
		verifiedTotal:        g.verifiedTotal.Load(),
		lostTotal:            g.lostTotal.Load(),
		transientErrorsTotal: g.transientErrorsTotal.Load(),
		wakeTriggersTotal:    g.wakeTriggersTotal.Load(),
	}
}

// RenewWriterLease keeps lease extended with renew every ttl/3 until the returned stop is called, and returns the
// fence of the manager's outward sends. It renews once before it returns: the fence is sure from that renewal on, not
// from the acquisition, whose answer may have come late. The end of ctx (the manager's run; one already ended starts it at
// once) does not end the renewal: it goes on for at most WriterLeaseStopHold more, while the manager stops. A lease that
// expired meanwhile or during a process pause is taken back with reclaim; a superseded or released one ends the fence and
// calls onLost so the stale manager stops. The fence ends before stop returns or onLost is called, and once stop
// returned, the renewal logs nothing more.
func RenewWriterLease(ctx context.Context, renew, reclaim LeaseExtend, lease *db.ManagerWriterLease, ttl time.Duration, onLost func(), logf func(string, ...any)) (stop func(), fence *WriterLeaseFence) {
	return renewWriterLease(ctx, renew, reclaim, lease, ttl, WriterLeaseStopHold, onLost, logf)
}

// RenewWriterLeaseHandle keeps the lease referenced by handle extended in place (supporting live
// LeaseHandle.UpdateLease swaps) and coordinates with an optional LeaseWakeGuard on each tick.
func RenewWriterLeaseHandle(ctx context.Context, renew, reclaim LeaseExtend, handle *LeaseHandle, ttl time.Duration, guard *LeaseWakeGuard, onLost func(), logf func(string, ...any)) (stop func(), fence *WriterLeaseFence) {
	return renewWriterLeaseHandle(ctx, renew, reclaim, handle, ttl, WriterLeaseStopHold, guard, onLost, logf)
}

func renewWriterLease(ctx context.Context, renew, reclaim LeaseExtend, lease *db.ManagerWriterLease, ttl, hold time.Duration, onLost func(), logf func(string, ...any)) (func(), *WriterLeaseFence) {
	return renewWriterLeaseHandle(ctx, renew, reclaim, NewLeaseHandle(lease), ttl, hold, nil, onLost, logf)
}

func renewWriterLeaseHandle(ctx context.Context, renew, reclaim LeaseExtend, handle *LeaseHandle, ttl, hold time.Duration, guard *LeaseWakeGuard, onLost func(), logf func(string, ...any)) (func(), *WriterLeaseFence) {
	stop, _, fence := renewWriterLeaseHandleControlled(ctx, renew, reclaim, handle, ttl, hold, guard, nil, nil, nil, nil, nil, nil, nil, onLost, logf)
	return stop, fence
}

func renewWriterLeaseHandleCancelable(ctx context.Context, renew, reclaim LeaseExtend, handle *LeaseHandle, ttl, hold time.Duration, guard *LeaseWakeGuard, onLost func(), logf func(string, ...any)) (stop func(), cancelAsync func(), fence *WriterLeaseFence) {
	return renewWriterLeaseHandleControlled(ctx, renew, reclaim, handle, ttl, hold, guard, nil, nil, nil, nil, nil, nil, nil, onLost, logf)
}

func renewWriterLeaseHandleControlled(
	ctx context.Context,
	renew, reclaim LeaseExtend,
	handle *LeaseHandle,
	ttl, hold time.Duration,
	guard *LeaseWakeGuard,
	preFence *WriterLeaseFence,
	preRenewCtx context.Context,
	preCancel context.CancelFunc,
	paused *atomic.Bool,
	pauseMu *sync.Mutex,
	inFlightMu *sync.Mutex,
	inFlightCancel *context.CancelFunc,
	onLost func(),
	logf func(string, ...any),
) (stop func(), cancelAsync func(), fence *WriterLeaseFence) {
	interval := max(ttl/3, time.Millisecond) // the fence's stretch (two thirds of the TTL) spans two renewals
	timeout := min(interval, 5*time.Second)
	slow := WriterLeaseSlowThreshold(ttl)
	sure := ttl - ttl/3
	if logf == nil {
		logf = func(string, ...any) {}
	}
	fence = preFence
	if fence == nil {
		fence = newWriterLeaseFence()
	}
	if guard != nil {
		guard.SetFence(fence)
	}
	renewCtx, cancel := preRenewCtx, preCancel
	if renewCtx == nil || cancel == nil {
		renewCtx, cancel = context.WithCancel(context.WithoutCancel(db.Control(ctx)))
	}
	setInFlight := func(c context.CancelFunc) {
		if inFlightMu == nil || inFlightCancel == nil {
			return
		}
		inFlightMu.Lock()
		*inFlightCancel = c
		shouldCancel := c != nil && paused != nil && paused.Load()
		inFlightMu.Unlock()
		if shouldCancel {
			c()
		}
	}
	done, first := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		cause := errWriterLeaseStopped
		defer func() { fence.end(cause) }()
		firstDone := sync.OnceFunc(func() { close(first) })
		defer firstDone()
		t := time.NewTicker(interval)
		defer t.Stop()
		var held *time.Timer
		var holdDeadline time.Time
		defer func() {
			if held != nil {
				held.Stop()
			}
		}()
		running, holding := ctx.Done(), (<-chan time.Time)(nil)
		for again := false; ; again = true { // the first round right away
			if again {
				select {
				case <-renewCtx.Done():
					return
				case <-running: // the run ended: the hold starts, and stop ends it sooner
					running, held = nil, time.NewTimer(hold)
					holdDeadline = time.Now().Add(hold)
					holding = held.C
					continue
				case <-holding:
					logf("writer lease (epoch %d): still stopping after %s; renewal ends, sends stop and the lease lapses", handle.Epoch(), hold)
					cause = fmt.Errorf("%w: still stopping after %s", db.ErrWriterLeaseLost, hold)
					return
				case <-t.C:
				}
			}
			if pauseMu != nil {
				pauseMu.Lock()
			}
			if paused != nil && paused.Load() {
				if pauseMu != nil {
					pauseMu.Unlock()
				}
				firstDone()
				continue
			}
			lease := handle.Current()
			if lease == nil {
				if pauseMu != nil {
					pauseMu.Unlock()
				}
				firstDone()
				continue
			}
			if again && guard != nil {
				if need, reason := guard.NeedsVerify(); need {
					verifyBudget := timeout
					if !holdDeadline.IsZero() {
						rem := time.Until(holdDeadline)
						if rem <= 0 {
							if pauseMu != nil {
								pauseMu.Unlock()
							}
							logf("writer lease (epoch %d): still stopping after %s; renewal ends, sends stop and the lease lapses", handle.Epoch(), hold)
							cause = fmt.Errorf("%w: still stopping after %s", db.ErrWriterLeaseLost, hold)
							return
						}
						verifyBudget = min(verifyBudget, rem)
					}
					vctx, vcancel := context.WithTimeout(renewCtx, verifyBudget)
					guard.wakeTriggersTotal.Add(1)
					werr := guard.verifyOnceCoalesced(vctx, "renew_tick:"+reason)
					vcancel()
					if werr == nil {
						if pauseMu != nil {
							pauseMu.Unlock()
						}
						firstDone()
						continue
					}
					if errors.Is(werr, db.ErrWriterLeaseLost) {
						if pauseMu != nil {
							pauseMu.Unlock()
						}
						cause = werr
						return
					}
					if renewCtx.Err() != nil {
						if pauseMu != nil {
							pauseMu.Unlock()
						}
						return
					}
				}
			}
			var timing db.WriterLeaseTiming
			timedCtx := db.WithWriterLeaseTiming(renewCtx, &timing)
			callBudget := timeout
			if !holdDeadline.IsZero() {
				rem := time.Until(holdDeadline)
				if rem <= 0 {
					if pauseMu != nil {
						pauseMu.Unlock()
					}
					logf("writer lease (epoch %d): still stopping after %s; renewal ends, sends stop and the lease lapses", handle.Epoch(), hold)
					cause = fmt.Errorf("%w: still stopping after %s", db.ErrWriterLeaseLost, hold)
					return
				}
				callBudget = min(callBudget, rem)
			}
			callCtx, callCancel := context.WithTimeout(timedCtx, callBudget)
			setInFlight(callCancel)
			var startMono, startWall time.Time
			if guard != nil {
				startMono, startWall = guard.readClocks()
			}
			start := time.Now()
			err := renew(callCtx, lease, ttl)
			total := time.Since(start)
			setInFlight(nil)
			callCancel()
			if err == nil && total >= slow {
				logf("writer lease renew slow (epoch %d, %s)", lease.Epoch, WriterLeaseDiag(&timing, nil, total))
			}
			if errors.Is(err, db.ErrWriterLeaseLost) && renewCtx.Err() == nil {
				if (paused != nil && paused.Load()) || !sameLeaseBinding(handle.Current(), lease) {
					if pauseMu != nil {
						pauseMu.Unlock()
					}
					firstDone()
					continue
				}
				timing = db.WriterLeaseTiming{}
				if guard != nil {
					startMono, startWall = guard.readClocks()
				}
				start = time.Now()
				reclaimCtx, reclaimCancel := context.WithTimeout(timedCtx, callBudget)
				setInFlight(reclaimCancel)
				err = ReclaimWriterLease(reclaimCtx, reclaim, lease, ttl, callBudget, logf)
				setInFlight(nil)
				reclaimCancel()
				total = time.Since(start)
			}
			if pauseMu != nil {
				pauseMu.Unlock()
			}
			if err == nil {
				fence.extend(start, sure)
				if guard != nil {
					guard.noteHealthyAt(startMono, startWall)
				}
				firstDone()
				continue
			}
			if renewCtx.Err() != nil {
				return
			}
			if paused != nil && paused.Load() {
				firstDone()
				continue
			}
			if errors.Is(err, db.ErrWriterLeaseLost) {
				if (paused != nil && paused.Load()) || !sameLeaseBinding(handle.Current(), lease) {
					firstDone()
					continue
				}
				logf("writer lease lost (epoch %d superseded or released, %s): stopping manager", lease.Epoch, WriterLeaseDiag(&timing, err, total))
				cause = err
				fence.end(cause)
				if onLost != nil {
					onLost()
				}
				return
			}
			logf("writer lease renew failed (epoch %d, %s): %v", lease.Epoch, WriterLeaseDiag(&timing, err, total), err)
			firstDone()
		}
	}()
	<-first
	return func() {
		cancel()
		<-done
	}, cancel, fence
}

// WriterLeaseStore is the store subset used by StartWriterLeaseSession and ReleaseWriterLease.
type WriterLeaseStore interface {
	AcquireManagerWriterLease(ctx context.Context, holder string, ttl time.Duration) (*db.ManagerWriterLease, error)
	RenewManagerWriterLease(ctx context.Context, lease *db.ManagerWriterLease, ttl time.Duration) error
	ReclaimManagerWriterLease(ctx context.Context, lease *db.ManagerWriterLease, ttl time.Duration) error
	ReleaseManagerWriterLease(ctx context.Context, lease *db.ManagerWriterLease) error
	SetWriterLease(lease *db.ManagerWriterLease)
	WriterLease() *db.ManagerWriterLease
}

// ReleaseWriterLease marks lease as released in Postgres (preserving epoch monotonicity). The released lease stays
// bound on store until the pool closes so any stray post-release write fails closed with db.ErrWriterLeaseLost.
func ReleaseWriterLease(store WriterLeaseStore, lease *db.ManagerWriterLease, timeout time.Duration, logf func(string, ...any)) {
	if store == nil || lease == nil {
		return
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	var timing db.WriterLeaseTiming
	ctx := db.WithWriterLeaseTiming(db.Control(context.Background()), &timing)
	relCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	if err := store.ReleaseManagerWriterLease(relCtx, lease); err != nil && logf != nil {
		logf("writer lease release (epoch %d, %s): %v", lease.Epoch, WriterLeaseDiag(&timing, err, time.Since(start)), err)
	}
}

// WriterLeaseSession coordinates a manager's acquired writer lease, atomic LeaseHandle,
// SideEffectGate, LeaseWakeGuard, and WriterLeaseFence through shutdown and hot handover.
type WriterLeaseSession struct {
	store          WriterLeaseStore
	handle         *LeaseHandle
	gate           *rpc.SideEffectGate
	guard          *LeaseWakeGuard
	fence          atomic.Pointer[WriterLeaseFence]
	stop           func()
	triggerLost    func()
	ttl            time.Duration
	release        time.Duration
	logf           func(string, ...any)
	renewPaused    atomic.Bool
	renewMu        sync.Mutex
	inFlightMu     sync.Mutex
	inFlightCancel context.CancelFunc
	skipRelease    atomic.Bool
}

// StartWriterLeaseSession acquires the writer lease, binds it to store, starts background
// renewal with a LeaseWakeGuard and SideEffectGate, and returns the live session.
func StartWriterLeaseSession(ctx context.Context, store WriterLeaseStore, holder string, ttl, retry, releaseTimeout time.Duration, onLost func(), logf func(string, ...any)) (*WriterLeaseSession, error) {
	lease, err := AcquireWriterLease(db.Control(ctx), store.AcquireManagerWriterLease, holder, ttl, retry, logf)
	if err != nil {
		return nil, err
	}
	return StartAdoptedWriterLeaseSession(ctx, store, lease, false, ttl, releaseTimeout, onLost, logf), nil
}

// StartAdoptedWriterLeaseSession builds a live WriterLeaseSession around an already-acquired,
// adopted (probation=true), or taken-back writer lease. When probation is true, SideEffectGate
// immediately enters ProbationEnforced mode until Confirm opens it.
func StartAdoptedWriterLeaseSession(ctx context.Context, store WriterLeaseStore, lease *db.ManagerWriterLease, probation bool, ttl, releaseTimeout time.Duration, onLost func(), logf func(string, ...any)) *WriterLeaseSession {
	store.SetWriterLease(lease)
	handle := NewLeaseHandle(lease)
	gate := rpc.NewSideEffectGate()
	gate.SetLogf(logf)
	if probation {
		gate.EnterProbationEnforced()
	}
	sess := &WriterLeaseSession{
		store:   store,
		handle:  handle,
		gate:    gate,
		ttl:     ttl,
		release: releaseTimeout,
		logf:    logf,
	}
	preFence := newWriterLeaseFence()
	preRenewCtx, preCancel := context.WithCancel(context.WithoutCancel(db.Control(ctx)))
	sess.fence.Store(preFence)
	var cancelRenew atomic.Pointer[func()]
	cancelFn := func() { preCancel() }
	cancelRenew.Store(&cancelFn)
	var lostOnce sync.Once
	triggerLost := func() {
		lostOnce.Do(func() {
			gate.Fence("writer_lease_lost")
			if f := sess.fence.Load(); f != nil {
				f.end(db.ErrWriterLeaseLost)
			}
			if c := cancelRenew.Load(); c != nil && *c != nil {
				(*c)()
			}
			if onLost != nil {
				onLost()
			}
		})
	}
	guard := NewLeaseWakeGuard(handle, store.ReclaimManagerWriterLease, ttl, gate, triggerLost, logf)
	guard.SetFence(preFence)
	guard.SetPaused(&sess.renewPaused)
	sess.guard = guard
	sess.triggerLost = triggerLost
	gate.SetBeforePass(guard.BeforePass)
	stopRenew, _, _ := renewWriterLeaseHandleControlled(
		ctx, store.RenewManagerWriterLease, store.ReclaimManagerWriterLease, handle, ttl, WriterLeaseStopHold,
		guard, preFence, preRenewCtx, preCancel, &sess.renewPaused, &sess.renewMu, &sess.inFlightMu, &sess.inFlightCancel, triggerLost, logf,
	)
	sess.stop = stopRenew
	return sess
}

func (s *WriterLeaseSession) Handle() *LeaseHandle       { return s.handle }
func (s *WriterLeaseSession) Gate() *rpc.SideEffectGate  { return s.gate }
func (s *WriterLeaseSession) WakeGuard() *LeaseWakeGuard { return s.guard }
func (s *WriterLeaseSession) RenewPaused() *atomic.Bool {
	if s == nil {
		return nil
	}
	return &s.renewPaused
}
func (s *WriterLeaseSession) Fence() *WriterLeaseFence {
	if s == nil {
		return nil
	}
	return s.fence.Load()
}
func (s *WriterLeaseSession) Epoch() int64 { return s.handle.Epoch() }
func (s *WriterLeaseSession) TriggerLost() {
	if s != nil && s.triggerLost != nil {
		s.triggerLost()
	}
}
func (s *WriterLeaseSession) VerifyWake(ctx context.Context) error {
	return s.guard.VerifyNow(ctx, "bus_wake")
}

// PauseRenewal halts background lease renewals, cancels any slow in-flight renewal call without exiting
// the renewal loop, and waits for it to settle before HandoverManagerWriterLease fences the old token.
func (s *WriterLeaseSession) PauseRenewal() {
	if s == nil {
		return
	}
	s.renewPaused.Store(true)
	s.inFlightMu.Lock()
	cancel := s.inFlightCancel
	s.inFlightMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.renewMu.Lock()
	s.renewMu.Unlock()
}

// ResumeRenewal re-enables background lease renewals after an aborted handover pre-fence.
func (s *WriterLeaseSession) ResumeRenewal() {
	if s == nil {
		return
	}
	s.renewPaused.Store(false)
}

// SwapLeaseAndRefresh binds a newly confirmed or taken-back lease to store, LeaseHandle,
// WriterLeaseFence, and LeaseWakeGuard, and resumes background renewals without over-extending the fence.
func (s *WriterLeaseSession) SwapLeaseAndRefresh(lease *db.ManagerWriterLease) {
	s.SwapLeaseAndRefreshAt(lease, time.Time{}, false)
}

// SwapLeaseAndRefreshAt atomically binds lease to store, LeaseHandle, WriterLeaseFence, and LeaseWakeGuard,
// extending the fence from pre-call renewStartedAt only when extended is true (the DB operation actually extended expires_at).
func (s *WriterLeaseSession) SwapLeaseAndRefreshAt(lease *db.ManagerWriterLease, renewStartedAt time.Time, extended bool) {
	if s == nil || lease == nil {
		return
	}
	s.renewMu.Lock()
	s.store.SetWriterLease(lease)
	s.handle.UpdateLease(lease)
	if extended && !renewStartedAt.IsZero() && s.ttl > 0 {
		if f := s.fence.Load(); f != nil {
			f.extend(renewStartedAt, s.ttl-s.ttl/3)
		}
	}
	if s.guard != nil {
		s.guard.NoteHealthy()
	}
	s.renewPaused.Store(false)
	s.renewMu.Unlock()
}

// SetSkipRelease prevents StopAndRelease from marking the lease released in Postgres (used when
// handing over to a successor or aborting Stage-A probation so parent TakeBack stays eligible).
func (s *WriterLeaseSession) SetSkipRelease(skip bool) {
	if s != nil {
		s.skipRelease.Store(skip)
	}
}

// StopWithoutRelease stops renewal and closes the wake guard while leaving the DB lease row unreleased.
func (s *WriterLeaseSession) StopWithoutRelease() {
	if s == nil {
		return
	}
	s.skipRelease.Store(true)
	if s.stop != nil {
		s.stop()
	}
	if s.guard != nil {
		s.guard.Close()
	}
	s.store.SetWriterLease(nil)
}

// StopAndRelease stops renewal, drains any in-flight wake verification, and releases the bound writer lease
// unless SetSkipRelease(true) was set for a hot-handover transition.
func (s *WriterLeaseSession) StopAndRelease() {
	if s == nil {
		return
	}
	if s.stop != nil {
		s.stop()
	}
	if s.guard != nil {
		s.guard.Close()
	}
	if s.skipRelease.Load() {
		s.store.SetWriterLease(nil)
		return
	}
	ReleaseWriterLease(s.store, s.handle.Current(), s.release, s.logf)
}

// ReclaimWriterLease extends lease with reclaim within timeout, also after it expired, as long as no other manager
// acquired it meanwhile.
func ReclaimWriterLease(ctx context.Context, reclaim LeaseExtend, lease *db.ManagerWriterLease, ttl, timeout time.Duration, logf func(string, ...any)) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	err := reclaim(ctx, lease, ttl)
	if err == nil && logf != nil {
		logf("writer lease reclaimed (epoch %d)", lease.Epoch)
	}
	return err
}

// ObserveWriteLeaseErr coalesces background reclaim checks after a fenced write reports ErrWriterLeaseLost.
func ObserveWriteLeaseErr(ctx context.Context, store WriterLeaseStore, lease *db.ManagerWriterLease, ttl, timeout time.Duration, beginReclaim func() bool, endReclaim func(), lostOnce func(func()), onLost func(), logf func(string, ...any)) {
	ObserveWriteLeaseErrPaused(ctx, store, lease, ttl, timeout, nil, beginReclaim, endReclaim, lostOnce, onLost, logf)
}

// ObserveWriteLeaseErrPaused is ObserveWriteLeaseErr that skips reclaim/onLost while paused is true during hot handover.
func ObserveWriteLeaseErrPaused(ctx context.Context, store WriterLeaseStore, lease *db.ManagerWriterLease, ttl, timeout time.Duration, paused *atomic.Bool, beginReclaim func() bool, endReclaim func(), lostOnce func(func()), onLost func(), logf func(string, ...any)) {
	if onLost == nil || store == nil || ctx.Err() != nil || lease == nil || (paused != nil && paused.Load()) || !beginReclaim() {
		return
	}
	go func() {
		defer endReclaim()
		if paused != nil && paused.Load() {
			return
		}
		err := ReclaimWriterLease(ctx, store.ReclaimManagerWriterLease, lease, ttl, timeout, logf)
		if err == nil || ctx.Err() != nil || (paused != nil && paused.Load()) {
			return
		}
		if !errors.Is(err, db.ErrWriterLeaseLost) {
			if logf != nil {
				logf("writer lease reclaim after state write failed (epoch %d): %v", lease.Epoch, err)
			}
			return
		}
		if !sameLeaseBinding(store.WriterLease(), lease) {
			return
		}
		lostOnce(func() {
			if logf != nil {
				logf("writer lease lost during state write (epoch %d): stopping manager", lease.Epoch)
			}
			onLost()
		})
	}()
}

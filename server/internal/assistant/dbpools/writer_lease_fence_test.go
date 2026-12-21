package dbpools

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

// renewalLog records a renewal's log lines and fails the test on a line logged after its stop returned.
type renewalLog struct {
	t       *testing.T
	mu      sync.Mutex
	lines   []string
	stopped bool
}

func (l *renewalLog) logf(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	line := fmt.Sprintf(format, args...)
	if l.stopped {
		l.t.Errorf("logged after the renewal's stop returned: %q", line)
	}
	l.lines = append(l.lines, line)
}

func (l *renewalLog) stop(stop func()) {
	stop()
	l.mu.Lock()
	l.stopped = true
	l.mu.Unlock()
}

func (l *renewalLog) count(part string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, part) {
			n++
		}
	}
	return n
}

// elapse lets d pass on the bubble's clock (synctest: nothing waits for real time).
func elapse(d time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	<-ctx.Done()
}

// The fence holds while renewals succeed, lapses two thirds of a TTL after the last one that succeeded began (a third
// before the lease can expire), reopens with the next one, and ends for good, with a cause, before stop returns.
func TestWriterLeaseFenceFollowsTheRenewals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = 300 * time.Millisecond
		var failing atomic.Bool
		var lastOK atomic.Int64 // when the last renewal that succeeded began
		renew := func(context.Context, *db.ManagerWriterLease, time.Duration) error {
			if failing.Load() {
				return errors.New("database unreachable")
			}
			lastOK.Store(time.Now().UnixNano())
			return nil
		}
		log := &renewalLog{t: t}
		stop, fence := renewWriterLease(t.Context(), renew, renew, &db.ManagerWriterLease{Epoch: 1}, ttl, time.Minute, nil, log.logf)

		elapse(2 * ttl)
		held := fence.Context()
		if held.Err() != nil {
			t.Fatalf("the fence ended while every renewal succeeded: %v", context.Cause(held))
		}
		failing.Store(true)
		<-held.Done()
		if sure := time.Since(time.Unix(0, lastOK.Load())); sure != ttl-ttl/3 {
			t.Errorf("the fence lapsed %s after the last renewal that succeeded began, want %s", sure, ttl-ttl/3)
		}
		if err := context.Cause(held); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Errorf("a lapsed fence's cause %v, want one that wraps %v", err, db.ErrWriterLeaseLost)
		}
		if fence.Context().Err() == nil {
			t.Fatal("the fence reopened without a renewal")
		}

		failing.Store(false)
		elapse(ttl / 2) // the next renewal (every ttl/3) succeeds
		reopened := fence.Context()
		if reopened.Err() != nil {
			t.Fatalf("a renewal that succeeded did not reopen the lapsed fence: %v", context.Cause(reopened))
		}
		log.stop(stop)
		if err := context.Cause(reopened); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Errorf("the fence after stop: %v, want it ended with a cause that wraps %v", err, db.ErrWriterLeaseLost)
		}
		elapse(time.Minute)
	})
}

// The stop hold running out ends the renewal and the fence, logged once; nothing is logged after stop returned.
func TestWriterLeaseFenceEndsWhenTheHoldRunsOut(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl, hold = 300 * time.Millisecond, time.Second
		renew := func(context.Context, *db.ManagerWriterLease, time.Duration) error { return nil }
		log := &renewalLog{t: t}
		run, end := context.WithCancel(t.Context())
		end() // a run that ended before the renewal started starts the hold at once
		start := time.Now()
		stop, fence := renewWriterLease(run, renew, renew, &db.ManagerWriterLease{Epoch: 1}, ttl, hold, end, log.logf)
		<-fence.Context().Done()
		if took := time.Since(start); took != hold {
			t.Errorf("the fence ended %s into the stop, want at the end of the %s hold", took, hold)
		}
		if err := context.Cause(fence.Context()); !errors.Is(err, db.ErrWriterLeaseLost) || !strings.Contains(err.Error(), "still stopping") {
			t.Errorf("the fence's cause %v, want the hold that ran out", err)
		}
		log.stop(stop)
		elapse(3 * hold)
		if n := log.count("still stopping after"); n != 1 {
			t.Errorf("the hold that ran out was logged %d times, want once", n)
		}
	})
}

// A lease lost during the run ends the fence before onLost stops the manager, and leaves no hold behind: no timer logs
// a stop that is still going on, and stop returns at once.
func TestWriterLeaseLostDuringTheRunLeavesNoHold(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl, hold = 300 * time.Millisecond, time.Second
		var renewals atomic.Int32
		lost := func(context.Context, *db.ManagerWriterLease, time.Duration) error {
			if renewals.Add(1) == 1 {
				return nil // the round before RenewWriterLease returns: lost later, while the manager runs
			}
			return db.ErrWriterLeaseLost
		}
		log := &renewalLog{t: t}
		run, end := context.WithCancel(t.Context())
		var fenceRef atomic.Pointer[WriterLeaseFence]
		onLost := func() {
			if f := fenceRef.Load(); f == nil || f.Context().Err() == nil {
				t.Error("onLost ran while the fence still let the manager send")
			}
			end() // assistant/main.go: onLost stops the manager
		}
		stop, fence := renewWriterLease(run, lost, lost, &db.ManagerWriterLease{Epoch: 1}, ttl, hold, onLost, log.logf)
		fenceRef.Store(fence)
		<-run.Done()
		elapse(3 * hold)
		synctest.Wait()
		log.stop(stop)
		if n := log.count("still stopping after"); n != 0 {
			t.Errorf("a renewal that ended on a lost lease logged a stop hold %d times", n)
		}
		if log.count("writer lease lost") != 1 {
			t.Errorf("the lost lease was not logged once: %q", log.lines)
		}
	})
}

// The fence is sure only after a renewal it timed itself: not before the round RenewWriterLease runs before it returns
// succeeded (not from the acquisition, whose answer may have come late), and not from a renewal whose answer came
// later than the stretch it gives.
func TestWriterLeaseFenceSureOnlyAfterARenewalItTimed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = 300 * time.Millisecond
		var failing, slow atomic.Bool
		failing.Store(true)
		renew := func(context.Context, *db.ManagerWriterLease, time.Duration) error {
			if slow.Load() {
				elapse(ttl) // answered after the stretch it would give (two thirds of the TTL) ran out
			}
			if failing.Load() {
				return errors.New("database unreachable")
			}
			return nil
		}
		log := &renewalLog{t: t}
		stop, fence := renewWriterLease(t.Context(), renew, renew, &db.ManagerWriterLease{Epoch: 1}, ttl, time.Minute, nil, log.logf)
		defer log.stop(stop)
		if err := context.Cause(fence.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("the fence before any renewal succeeded: %v, want it ended with a cause that wraps %v", err, db.ErrWriterLeaseLost)
		}
		failing.Store(false)
		elapse(ttl / 2) // the next round succeeds
		if err := fence.Context().Err(); err != nil {
			t.Fatalf("a renewal that succeeded did not make the fence sure: %v", context.Cause(fence.Context()))
		}
		slow.Store(true)
		elapse(ttl + ttl/3) // one slow renewal answered, the next one under way
		synctest.Wait()
		if fence.Context().Err() == nil {
			t.Error("a renewal answered after its stretch ran out made the fence sure")
		}
	})
}

// Context checks the stretch by the wall clock too, at once: a clock stepped forward (or a machine resumed from
// suspend, whose monotonic clock stood still) ends it without waiting for a timer, and the next renewal reopens it.
func TestWriterLeaseFenceChecksTheWallClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const ttl = 300 * time.Millisecond
		renew := func(context.Context, *db.ManagerWriterLease, time.Duration) error { return nil }
		log := &renewalLog{t: t}
		stop, fence := renewWriterLease(t.Context(), renew, renew, &db.ManagerWriterLease{Epoch: 1}, ttl, time.Minute, nil, log.logf)
		defer log.stop(stop)
		if err := fence.Context().Err(); err != nil {
			t.Fatalf("the fence after its first renewal: %v", context.Cause(fence.Context()))
		}
		fence.mu.Lock()
		fence.wall = func() time.Time { return time.Now().Add(ttl) }
		fence.mu.Unlock()
		if err := context.Cause(fence.Context()); !errors.Is(err, db.ErrWriterLeaseLost) {
			t.Fatalf("the fence after the wall clock stepped past its stretch: %v, want it ended", err)
		}
		fence.mu.Lock()
		fence.wall = nil
		fence.mu.Unlock()
		elapse(ttl / 2)
		if err := fence.Context().Err(); err != nil {
			t.Fatalf("the next renewal did not reopen the fence: %v", context.Cause(fence.Context()))
		}
	})
}

// settings is one manager process's store as the journal uses it: the settings of a real Postgres pool, fenced by the
// writer lease bound to that pool.
type settings struct {
	platform.Store // nil: the journal reads and writes settings only
	pool           *db.DB
}

func (s settings) Setting(ctx context.Context, key string, out any) (bool, error) {
	return s.pool.Setting(ctx, key, out)
}

func (s settings) PutSetting(ctx context.Context, key string, v any) error {
	return s.pool.PutSetting(ctx, key, v)
}

// sendPort is one manager's journal port. DeliverResult records each result handed to its conversation; with hold
// set it first waits there, as a slow node call does, and gives up when its context (the fence's) ends.
type sendPort struct {
	*platformtest.FakeBase
	fence         *WriterLeaseFence // nil: this test's next manager, which keeps its lease
	hold, entered chan struct{}
	enterOnce     sync.Once
	mu            sync.Mutex
	delivered     []approvaldurable.JournalEntry
}

var _ approvaldurable.JournalPort = (*sendPort)(nil)

func newSendPort(t *testing.T, pool *db.DB, fence *WriterLeaseFence, held bool) *sendPort {
	p := &sendPort{FakeBase: platformtest.NewBase(t), fence: fence}
	p.SetStore(settings{pool: pool})
	if held {
		p.hold, p.entered = make(chan struct{}), make(chan struct{})
	}
	return p
}

func (p *sendPort) LeaseContext() context.Context { return p.fence.Context() }

func (p *sendPort) DeliverResult(ctx context.Context, entry approvaldurable.JournalEntry) error {
	if p.hold != nil {
		p.enterOnce.Do(func() { close(p.entered) })
		select {
		case <-p.hold:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delivered = append(p.delivered, entry)
	return nil
}

func (p *sendPort) deliveries() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.delivered)
}

func (p *sendPort) FinishRecovered(approvaldurable.JournalEntry) error { return nil }
func (p *sendPort) RevokeDetachedGrant(context.Context, approvaldurable.JournalEntry) error {
	return nil
}
func (p *sendPort) OwnsDetachedWaiting(approvaldurable.JournalEntry) bool { return false }
func (p *sendPort) OwnsDurableWaiting(approvaldurable.JournalEntry) bool  { return false }
func (p *sendPort) RestoreInteractions(context.Context)                   {}
func (p *sendPort) ReconcileInterrupted(context.Context)                  {}
func (p *sendPort) HistoryTimeout() time.Duration                         { return time.Second }
func (p *sendPort) RetainDetachedWaiting(context.Context, approvaldurable.JournalEntry) (bool, error) {
	return false, nil
}
func (p *sendPort) RetainDurableWaiting(context.Context, approvaldurable.JournalEntry) (bool, error) {
	return false, nil
}

// startDelivery makes an approval's result durable in the old manager's journal and starts handing it over; it
// returns once the handover waits on the node, and the returned channel closes when that pass ended.
func startDelivery(t *testing.T, journal *approvaldurable.JournalFlow, port *sendPort, id string) <-chan struct{} {
	t.Helper()
	journal.Mu.Lock()
	if !journal.LoadLocked(port, t.Context()) {
		journal.Mu.Unlock()
		t.Fatal("the old manager could not load its journal")
	}
	journal.Journal.SetList([]approvaldurable.JournalEntry{{ID: id, MachineID: "mac", SessionID: "s1", Status: "approved",
		Result: "Approval " + id + " is applied.", Finalized: true, UpdatedAt: time.Now().UTC()}})
	err := journal.SaveLocked(port, t.Context())
	journal.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	delivering := make(chan struct{})
	go func() {
		defer close(delivering)
		journal.DeliverResults(port)
	}()
	<-port.entered
	return delivering
}

// nextDelivers lets the next manager deliver what its journal holds, and returns how many results it handed over.
func nextDelivers(t *testing.T, pool *db.DB) int {
	t.Helper()
	port := newSendPort(t, pool, nil, false)
	var journal approvaldurable.JournalFlow
	journal.DeliverResults(port)
	return port.deliveries()
}

// A stop held up past the hold (here by a background job that does not end with the run: kernel.Jobs waits for its
// jobs without a deadline) lets the lease lapse, and the next manager delivers what the journal holds. The old
// manager's send that was still under way ended with its fence before then: the conversation is told the result once.
func TestWriterLeaseStopPastTheHoldDeliversTheResultOnce(t *testing.T) {
	oldPool, nextPool := twoManagerStores(t)
	ctx := t.Context()
	oldLease, err := takeLease(ctx, oldPool, "old")
	if err != nil {
		t.Fatal(err)
	}
	run, sigterm := context.WithCancel(ctx)
	const hold = 3 * leaseTTL / 2
	stopRenewal, fence := renewWriterLease(run, oldPool.RenewManagerWriterLease, oldPool.ReclaimManagerWriterLease, oldLease, leaseTTL, hold, sigterm, t.Logf)
	defer stopRenewal()

	var jobs kernel.Jobs
	jobStarted, jobRelease, jobsStopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	stopJobs := jobs.Start(run, func() []modapi.BackgroundJob {
		return []modapi.BackgroundJob{{Owner: "task-workspace", Name: "slow-cleanup-job", Run: func(jctx context.Context) error {
			close(jobStarted)
			<-jctx.Done()
			<-jobRelease // its cleanup outlasts the hold
			return nil
		}}}
	}, t.Logf)
	go func() { // the stop waits for its background jobs (assistant/service_run.go) once the run ended
		defer close(jobsStopped)
		<-run.Done()
		stopJobs()
	}()
	t.Cleanup(func() {
		sigterm()
		close(jobRelease)
		<-jobsStopped
	})
	<-jobStarted

	old := newSendPort(t, oldPool, fence, true)
	var oldJournal approvaldurable.JournalFlow
	delivering := startDelivery(t, &oldJournal, old, "ix_past_hold")
	sigterm()

	wait, cancel := context.WithTimeout(ctx, 20*leaseTTL)
	defer cancel()
	nextLease, err := takeLease(wait, nextPool, "next")
	if err != nil || nextLease.Epoch != oldLease.Epoch+1 {
		t.Fatalf("the next manager gets epoch %d once the hold ran out: lease %+v, err %v", oldLease.Epoch+1, nextLease, err)
	}
	if fence.Context().Err() == nil {
		t.Error("the next manager got the lease while the old manager's fence still let it send")
	}
	select {
	case <-jobsStopped:
		t.Fatal("the old manager's stop ended before the hold ran out")
	default:
	}
	next := nextDelivers(t, nextPool)
	close(old.hold) // the node answers the old manager's send, if it still waits for one
	<-delivering

	if got := old.deliveries() + next; got != 1 || next != 1 {
		t.Fatalf("approval result delivered %d times (old manager %d, next manager %d), want once by the next manager", got, old.deliveries(), next)
	}
}

// A renewal that fails during the stop ends the old manager's sends before the next manager can deliver: a lease taken
// over ends the fence with onLost (a no-op for a manager already stopping), and a database that keeps failing lets the
// fence lapse a third of the TTL before the lease expires. A lease lost while the manager runs leaves no hold behind.
func TestWriterLeaseRenewalFailingDuringTheStop(t *testing.T) {
	t.Run("taken over: the fence ends and only the next manager delivers", func(t *testing.T) {
		oldPool, nextPool := twoManagerStores(t)
		ctx := t.Context()
		oldLease, err := takeLease(ctx, oldPool, "old")
		if err != nil {
			t.Fatal(err)
		}
		run, sigterm := context.WithCancel(ctx)
		lost := make(chan struct{})
		var lostOnce sync.Once
		stopRenewal, fence := RenewWriterLease(run, oldPool.RenewManagerWriterLease, oldPool.ReclaimManagerWriterLease, oldLease, leaseTTL, func() {
			sigterm() // assistant/main.go's onLost: the run it cancels has already ended
			lostOnce.Do(func() { close(lost) })
		}, t.Logf)
		defer stopRenewal()
		old := newSendPort(t, oldPool, fence, true)
		var oldJournal approvaldurable.JournalFlow
		delivering := startDelivery(t, &oldJournal, old, "ix_taken_over")
		sigterm()

		nextLease, err := nextPool.TakeoverManagerWriterLease(ctx, "next", leaseTTL)
		if err != nil || nextLease.Epoch != oldLease.Epoch+1 {
			t.Fatalf("takeover: lease %+v, err %v", nextLease, err)
		}
		nextPool.SetWriterLease(nextLease)
		<-lost
		if fence.Context().Err() == nil {
			t.Error("the old manager's fence outlived its lost lease")
		}
		next := nextDelivers(t, nextPool)
		close(old.hold)
		<-delivering
		if got := old.deliveries() + next; got != 1 || next != 1 {
			t.Fatalf("approval result delivered %d times (old manager %d, next manager %d), want once by the next manager", got, old.deliveries(), next)
		}
	})

	t.Run("a failing database: the fence lapses before the lease expires", func(t *testing.T) {
		oldPool, nextPool := twoManagerStores(t)
		ctx := t.Context()
		oldLease, err := takeLease(ctx, oldPool, "old")
		if err != nil {
			t.Fatal(err)
		}
		var failing atomic.Bool
		renew := func(c context.Context, l *db.ManagerWriterLease, ttl time.Duration) error {
			if failing.Load() {
				return errors.New("simulated transient postgres error")
			}
			return oldPool.RenewManagerWriterLease(c, l, ttl)
		}
		run, sigterm := context.WithCancel(ctx)
		stopRenewal, fence := RenewWriterLease(run, renew, oldPool.ReclaimManagerWriterLease, oldLease, leaseTTL, sigterm, t.Logf)
		defer stopRenewal()
		old := newSendPort(t, oldPool, fence, true)
		var oldJournal approvaldurable.JournalFlow
		delivering := startDelivery(t, &oldJournal, old, "ix_failing_db")
		failing.Store(true)
		sigterm()

		wait, cancel := context.WithTimeout(ctx, 10*leaseTTL)
		defer cancel()
		nextLease, err := takeLease(wait, nextPool, "next")
		if err != nil || nextLease.Epoch != oldLease.Epoch+1 {
			t.Fatalf("the next manager gets epoch %d once the old lease expired: lease %+v, err %v", oldLease.Epoch+1, nextLease, err)
		}
		if fence.Context().Err() == nil {
			t.Error("the next manager got the lease while the old manager's fence still let it send")
		}
		next := nextDelivers(t, nextPool)
		close(old.hold)
		<-delivering
		if got := old.deliveries() + next; got != 1 || next != 1 {
			t.Fatalf("approval result delivered %d times (old manager %d, next manager %d), want once by the next manager", got, old.deliveries(), next)
		}
	})

	t.Run("lost during the run: no hold is left behind", func(t *testing.T) {
		oldPool, nextPool := twoManagerStores(t)
		ctx := t.Context()
		oldLease, err := takeLease(ctx, oldPool, "old")
		if err != nil {
			t.Fatal(err)
		}
		run, sigterm := context.WithCancel(ctx)
		log := &renewalLog{t: t}
		const hold = 2 * leaseTTL / 3
		stopRenewal, fence := renewWriterLease(run, oldPool.RenewManagerWriterLease, oldPool.ReclaimManagerWriterLease, oldLease, leaseTTL, hold, sigterm, log.logf)
		t.Cleanup(func() { log.stop(stopRenewal) })
		if _, err := nextPool.TakeoverManagerWriterLease(ctx, "next", leaseTTL); err != nil {
			t.Fatal(err)
		}
		<-run.Done() // onLost stopped the manager
		if fence.Context().Err() == nil {
			t.Error("the fence outlived the lost lease")
		}
		wait, cancel := context.WithTimeout(ctx, 5*hold+leaseTTL)
		<-wait.Done()
		cancel()
		log.stop(stopRenewal)
		if n := log.count("still stopping after"); n != 0 {
			t.Errorf("a renewal that ended on a lost lease logged a stop hold %d times: %q", n, log.lines)
		}
		if log.count("writer lease lost") != 1 {
			t.Errorf("the lost lease was not logged once: %q", log.lines)
		}
	})
}

// The reviewer's late acquisition: the answer that granted the lease reaches the manager more than a third of the TTL
// after the database set its expiry, and the renewals then fail. A fence anchored on the moment the renewal started
// would still let the old manager send when the next manager acquires the expired lease; the fence, sure only after a
// renewal it timed, lets only the next manager deliver.
func TestWriterLeaseAcquiredLateIsNotSure(t *testing.T) {
	oldPool, nextPool := twoManagerStores(t)
	ctx := t.Context()
	oldLease, err := takeLease(ctx, oldPool, "old")
	if err != nil {
		t.Fatal(err)
	}
	old := newSendPort(t, oldPool, nil, false)
	var oldJournal approvaldurable.JournalFlow
	oldJournal.Mu.Lock()
	if !oldJournal.LoadLocked(old, ctx) {
		oldJournal.Mu.Unlock()
		t.Fatal("the old manager could not load its journal")
	}
	oldJournal.Journal.SetList([]approvaldurable.JournalEntry{{ID: "ix_late_acquire", MachineID: "mac", SessionID: "s1", Status: "approved",
		Result: "Approval ix_late_acquire is applied.", Finalized: true, UpdatedAt: time.Now().UTC()}})
	err = oldJournal.SaveLocked(old, ctx)
	oldJournal.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	late, cancel := context.WithTimeout(ctx, leaseTTL/3+leaseTTL/6)
	<-late.Done() // the acquisition's answer arrives late
	cancel()
	failing := func(context.Context, *db.ManagerWriterLease, time.Duration) error {
		return errors.New("database unreachable")
	}
	run, sigterm := context.WithCancel(ctx)
	defer sigterm()
	stopRenewal, fence := renewWriterLease(run, failing, failing, oldLease, leaseTTL, time.Minute, sigterm, t.Logf)
	defer stopRenewal()
	old.fence = fence

	wait, cancelWait := context.WithTimeout(ctx, 10*leaseTTL)
	defer cancelWait()
	nextLease, err := takeLease(wait, nextPool, "next")
	if err != nil || nextLease.Epoch != oldLease.Epoch+1 {
		t.Fatalf("the next manager gets epoch %d once the old lease expired: lease %+v, err %v", oldLease.Epoch+1, nextLease, err)
	}
	if fence.Context().Err() == nil {
		t.Error("the next manager acquired the lease while the old manager's fence still let it send")
	}
	oldJournal.DeliverResults(old)
	next := nextDelivers(t, nextPool)
	if got := old.deliveries() + next; got != 1 || next != 1 {
		t.Fatalf("approval result delivered %d times (old manager %d, next manager %d), want once by the next manager", got, old.deliveries(), next)
	}
}

package spendcap_test

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/spendcap"
)

type memWindowStore struct {
	mu        sync.Mutex
	rows      map[string]assistantwire.SpendingCapWindowUsage
	loads     atomic.Int32
	upserts   atomic.Int32
	loadErr   error
	upsertErr error
	onLoad    func(w string)
	onUpsert  func(u assistantwire.SpendingCapWindowUsage)
}

func (m *memWindowStore) key(w string, start time.Time) string {
	return w + "|" + start.UTC().Format(time.RFC3339)
}

func (m *memWindowStore) LoadSpendCapWindow(_ context.Context, w string, start time.Time) (assistantwire.SpendingCapWindowUsage, time.Time, bool, error) {
	m.loads.Add(1)
	m.mu.Lock()
	hook, lerr := m.onLoad, m.loadErr
	m.mu.Unlock()
	if hook != nil {
		hook(w)
	}
	if lerr != nil {
		return assistantwire.SpendingCapWindowUsage{}, time.Time{}, false, lerr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.rows[m.key(w, start)]
	return u, time.Now().UTC(), ok, nil
}

func (m *memWindowStore) UpsertSpendCapWindow(_ context.Context, u assistantwire.SpendingCapWindowUsage) error {
	m.mu.Lock()
	hook, uerr := m.onUpsert, m.upsertErr
	m.mu.Unlock()
	if hook != nil {
		hook(u)
	}
	if uerr != nil {
		return uerr
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rows == nil {
		m.rows = map[string]assistantwire.SpendingCapWindowUsage{}
	}
	m.rows[m.key(u.Window, u.PeriodStart)] = u
	m.upserts.Add(1)
	return nil
}

func TestSpendCapSafetyDailyBreakerShadowEnforceExemptP0AndRollover(t *testing.T) {
	t.Parallel()
	clk := &fakeClock{now: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}
	pricer := func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0, Output: 10.0} } // $10/M tokens
	var notices atomic.Int32
	ws := &memWindowStore{}

	lim := spendcap.New(
		spendcap.WithClock(clk.Now),
		spendcap.WithPricer(pricer),
		spendcap.WithWindowStore(ws),
		spendcap.WithPersistInterval(10*time.Second),
		spendcap.WithNotify(func(context.Context, assistantwire.SpendingCapNotice) { notices.Add(1) }),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeShadow, 5.0),
	)

	// UsageObserver runs strictly outside l.mu (calling lim.Snapshot() inside must not deadlock!).
	var obsCalls atomic.Int32
	lim.Configure(spendcap.WithUsageObserver(func(_ context.Context, model, source string, usage aiwire.Usage, costUSD float64) {
		_ = lim.Snapshot()
		if model == "m1" && costUSD > 0 {
			obsCalls.Add(1)
		}
	}))

	ctx := spendcap.WithCaller(context.Background(), assistantwire.SpendingCapCallerBackground, "worker")
	// Spend $6.00 (600k tokens @ $10/M) -> crosses $5.00 safety cap in shadow mode.
	fin, err := lim.BeginModelCall(ctx, "m1", "api")
	if err != nil {
		t.Fatalf("first call failed: %v", err)
	}
	fin("m1", aiwire.Usage{InputTokens: 600_000}, true, false)
	if obsCalls.Load() != 1 {
		t.Fatalf("usageObserver calls = %d, want 1", obsCalls.Load())
	}

	// Shadow mode: non-blocking, 0 P0 push notices, StateDegraded in breakerreg, immediate persist on breach.
	if err := lim.AdmitAgentRun(ctx, "mac", "agent"); err != nil {
		t.Fatalf("shadow safety cap must not block: %v", err)
	}
	if notices.Load() != 0 {
		t.Fatalf("shadow safety cap must emit 0 P0 notices, got %d", notices.Load())
	}
	if bs := lim.BreakerSnapshots(clk.Now()); len(bs) != 1 || bs[0].State() != breakerreg.StateDegraded {
		t.Fatalf("shadow breaker = %+v, want StateDegraded", bs)
	}
	if ws.upserts.Load() == 0 {
		t.Fatal("expected immediate persistence on safety cap breach")
	}

	// Enforce mode: non-P0 blocked, P0 exempt and accounted, StateOpen in breakerreg.
	lim.SetSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0)
	if _, err := lim.BeginModelCall(ctx, "m1", "api"); !spendcap.IsExceeded(err) {
		t.Fatalf("enforced safety cap non-P0 err = %v, want ExceededError", err)
	}
	upsertsBeforeP0 := ws.upserts.Load()
	p0Ctx := spendcap.WithPriority(ctx, assistantwire.SpendingCapPriorityP0)
	finP0, err := lim.BeginModelCall(p0Ctx, "m1", "api")
	if err != nil {
		t.Fatalf("enforced safety cap must exempt P0: %v", err)
	}
	finP0("m1", aiwire.Usage{InputTokens: 100_000}, true, false) // +$1.00 -> $7.00 (debounced within 10s interval)
	if ws.upserts.Load() != upsertsBeforeP0 {
		t.Fatalf("expected debounced persistence within interval: before=%d after=%d", upsertsBeforeP0, ws.upserts.Load())
	}
	if err := lim.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if bs := lim.BreakerSnapshots(clk.Now()); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
		t.Fatalf("enforced breaker = %+v, want StateOpen", bs)
	}

	// Simulated Manager restart hydrates $7.00 from WindowStore and immediately restores StateOpen.
	restarted := spendcap.New(
		spendcap.WithClock(clk.Now),
		spendcap.WithPricer(pricer),
		spendcap.WithWindowStore(ws),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
	)
	if err := restarted.HydrateWindows(ctx); err != nil {
		t.Fatalf("HydrateWindows: %v", err)
	}
	if snap := restarted.Snapshot(); snap.Daily.EstimatedCostUSD < 6.99 || snap.Monthly.EstimatedCostUSD < 6.99 {
		t.Fatalf("restart lost spend: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	if bs := restarted.BreakerSnapshots(clk.Now()); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
		t.Fatalf("post-restart breaker = %+v, want StateOpen", bs)
	}

	// Owner explicit policy takes authoritative precedence ($50 cap -> StateClosed, non-P0 allowed).
	if err := restarted.SetPolicy(assistantwire.SpendingCapPolicy{
		Enabled: true, Action: assistantwire.SpendingCapActionStop,
		Daily: assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(50.0)},
	}); err != nil {
		t.Fatal(err)
	}
	if bs := restarted.BreakerSnapshots(clk.Now()); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
		t.Fatalf("authoritative owner policy breaker = %+v, want StateClosed", bs)
	}
	if err := restarted.AdmitAgentRun(ctx, "mac", "agent"); err != nil {
		t.Fatalf("authoritative owner policy should allow: %v", err)
	}

	// Midnight rollover immediately reports StateClosed in BreakerSnapshots without mutating, and resets daily while keeping monthly.
	restarted.SetPolicy(assistantwire.SpendingCapPolicy{Enabled: false})
	tomorrow := clk.Now().Add(24 * time.Hour)
	if bs := restarted.BreakerSnapshots(tomorrow); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
		t.Fatalf("after-midnight read-only breaker = %+v, want StateClosed", bs)
	}
	clk.Advance(24 * time.Hour)
	if err := restarted.AdmitAgentRun(ctx, "mac", "agent"); err != nil {
		t.Fatalf("post-midnight call blocked: %v", err)
	}
	if snap := restarted.Snapshot(); snap.Daily.EstimatedCostUSD != 0 || snap.Monthly.EstimatedCostUSD < 6.99 {
		t.Fatalf("midnight rollover mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
}

func TestSpendCapRealPostgresRestartPersistence(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	store, err := db.Open(ctx, url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	pricer := func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0, Output: 10.0} }
	l1 := spendcap.New(
		spendcap.WithClock(func() time.Time { return now }),
		spendcap.WithPricer(pricer),
		spendcap.WithWindowStore(store),
		spendcap.WithPersistInterval(0),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
	)
	l1.RecordAgentUsage(ctx, "mac-1", "m1", "codex", 600_000, 0, 0, 0, 0) // $6.00
	if err := l1.Flush(ctx); err != nil {
		t.Fatalf("Flush: %v", err)
	}

	l2 := spendcap.New(
		spendcap.WithClock(func() time.Time { return now }),
		spendcap.WithPricer(pricer),
		spendcap.WithWindowStore(store),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
	)
	if err := l2.HydrateWindows(ctx); err != nil {
		t.Fatalf("HydrateWindows: %v", err)
	}
	if _, err := l2.BeginModelCall(ctx, "m1", "api"); !spendcap.IsExceeded(err) {
		t.Fatalf("post-PG-restart call err = %v, want ExceededError", err)
	}
	if bs := l2.BreakerSnapshots(now); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
		t.Fatalf("post-PG-restart breaker = %+v, want StateOpen", bs)
	}
}

func TestSpendCapHydrateAdditiveMergeAndUnhydratedFlushSafety(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	dStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	mStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	pricer := func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }

	seedStore := func() *memWindowStore {
		ws := &memWindowStore{rows: map[string]assistantwire.SpendingCapWindowUsage{}}
		ws.rows[ws.key(assistantwire.SpendingCapWindowDaily, dStart)] = assistantwire.SpendingCapWindowUsage{
			Window: assistantwire.SpendingCapWindowDaily, PeriodStart: dStart, ResetsAt: dStart.AddDate(0, 0, 1),
			Calls: 5, ModelCalls: 5, InputTokens: 500_000, TotalTokens: 500_000, EstimatedCostUSD: 5.0,
		}
		ws.rows[ws.key(assistantwire.SpendingCapWindowMonthly, mStart)] = assistantwire.SpendingCapWindowUsage{
			Window: assistantwire.SpendingCapWindowMonthly, PeriodStart: mStart, ResetsAt: mStart.AddDate(0, 1, 0),
			Calls: 20, ModelCalls: 20, InputTokens: 2_000_000, TotalTokens: 2_000_000, EstimatedCostUSD: 20.0,
		}
		return ws
	}

	// [B P0-1a] Pre-hydrate local usage + PG baseline merges additively (5 + 2 = 7, NOT max(5,2)=5), and 2nd hydrate is idempotent.
	ws := seedStore()
	lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithPricer(pricer))
	lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 200_000}, false) // $2.00 before store attached
	lim.Configure(spendcap.WithWindowStore(ws))
	if err := lim.HydrateWindows(ctx); err != nil {
		t.Fatalf("HydrateWindows 1: %v", err)
	}
	snap := lim.Snapshot()
	if snap.Daily.Calls != 6 || snap.Daily.EstimatedCostUSD < 6.99 || snap.Monthly.Calls != 21 || snap.Monthly.EstimatedCostUSD < 21.99 {
		t.Fatalf("additive hydrate mismatch: daily=%+v monthly=%+v", snap.Daily, snap.Monthly)
	}
	loadsAfterFirst := ws.loads.Load()
	if err := lim.HydrateWindows(ctx); err != nil {
		t.Fatalf("HydrateWindows 2: %v", err)
	}
	if ws.loads.Load() != loadsAfterFirst || lim.Snapshot().Daily.EstimatedCostUSD > 7.01 {
		t.Fatalf("2nd HydrateWindows must be idempotent no-op: loads=%d/%d daily=%+v", ws.loads.Load(), loadsAfterFirst, lim.Snapshot().Daily)
	}

	// [B P0-1b] Flush on unhydrated limiter with failing LoadSpendCapWindow MUST abort with 0 upserts (never wipe PG!).
	wsFail := seedStore()
	wsFail.loadErr = errors.New("pg load failed")
	limFail := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithPricer(pricer), spendcap.WithWindowStore(wsFail), spendcap.WithPersistInterval(time.Hour))
	limFail.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // $1.00
	if err := limFail.Flush(ctx); err == nil {
		t.Fatal("Flush must fail when pre-upsert hydration fails")
	}
	if wsFail.upserts.Load() != 0 {
		t.Fatalf("failed pre-hydrate Flush wiped PG: upserts=%d", wsFail.upserts.Load())
	}

	// [B P0-1c] Flush on unhydrated limiter with healthy store hydrates FIRST, merges additively ($5+$1=$6), and upserts $6.
	wsFail.loadErr = nil
	if err := limFail.Flush(ctx); err != nil {
		t.Fatalf("Flush after recovery: %v", err)
	}
	got, _, ok, _ := wsFail.LoadSpendCapWindow(ctx, assistantwire.SpendingCapWindowDaily, dStart)
	if !ok || got.EstimatedCostUSD < 5.99 || got.Calls != 6 {
		t.Fatalf("unhydrated Flush must merge before upsert: ok=%v got=%+v", ok, got)
	}
}

func TestSpendCapResetVsHydrateNoRevival(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	dStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	mStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	makeStore := func() *memWindowStore {
		ws := &memWindowStore{rows: map[string]assistantwire.SpendingCapWindowUsage{}}
		ws.rows[ws.key(assistantwire.SpendingCapWindowDaily, dStart)] = assistantwire.SpendingCapWindowUsage{
			Window: assistantwire.SpendingCapWindowDaily, PeriodStart: dStart, ResetsAt: dStart.AddDate(0, 0, 1),
			Calls: 5, EstimatedCostUSD: 5.0,
		}
		ws.rows[ws.key(assistantwire.SpendingCapWindowMonthly, mStart)] = assistantwire.SpendingCapWindowUsage{
			Window: assistantwire.SpendingCapWindowMonthly, PeriodStart: mStart, ResetsAt: mStart.AddDate(0, 1, 0),
			Calls: 20, EstimatedCostUSD: 20.0,
		}
		return ws
	}

	// [B P1-1a] UpkeepLoop 2nd HydrateWindows after Reset("daily") must NOT revive daily spend.
	ws1 := makeStore()
	lim1 := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithWindowStore(ws1))
	if err := lim1.HydrateWindows(ctx); err != nil {
		t.Fatal(err)
	}
	lim1.Reset(assistantwire.SpendingCapWindowDaily)
	if err := lim1.HydrateWindows(ctx); err != nil {
		t.Fatal(err)
	}
	if s := lim1.Snapshot(); s.Daily.EstimatedCostUSD != 0 || s.Monthly.EstimatedCostUSD < 19.99 {
		t.Fatalf("2nd HydrateWindows revived reset daily: daily=%+v monthly=%+v", s.Daily, s.Monthly)
	}

	// [B P1-1b] Concurrent Reset("daily") while LoadSpendCapWindow is in flight must NOT be overwritten by stale PG read.
	ws2 := makeStore()
	inLoad := make(chan struct{})
	releaseLoad := make(chan struct{})
	ws2.onLoad = func(w string) {
		if w == assistantwire.SpendingCapWindowDaily {
			close(inLoad)
			<-releaseLoad
		}
	}
	lim2 := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithPricer(func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }))
	lim2.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // $1.00 so Reset transition (Calls 1 -> 0) is observable deterministically
	lim2.Configure(spendcap.WithWindowStore(ws2))
	hydDone := make(chan error, 1)
	go func() { hydDone <- lim2.HydrateWindows(ctx) }()
	<-inLoad
	resetDone := make(chan struct{})
	go func() {
		lim2.Reset(assistantwire.SpendingCapWindowDaily)
		close(resetDone)
	}()
	deadline := time.Now().Add(2 * time.Second)
	for lim2.Snapshot().Daily.Calls != 0 {
		if time.Now().After(deadline) {
			close(releaseLoad)
			t.Fatal("timed out waiting for Reset to take effect")
		}
		runtime.Gosched()
	}
	close(releaseLoad)
	if err := <-hydDone; err != nil {
		t.Fatalf("HydrateWindows: %v", err)
	}
	<-resetDone
	if s := lim2.Snapshot(); s.Daily.EstimatedCostUSD != 0 || s.Daily.Calls != 0 || s.Monthly.EstimatedCostUSD < 20.99 {
		t.Fatalf("concurrent Reset vs HydrateWindows mismatch: daily=%+v monthly=%+v", s.Daily, s.Monthly)
	}
	ws2.mu.Lock()
	ws2.onLoad = nil
	ws2.mu.Unlock()
	gotD, _, ok, _ := ws2.LoadSpendCapWindow(ctx, assistantwire.SpendingCapWindowDaily, dStart)
	if !ok || gotD.EstimatedCostUSD != 0 {
		t.Fatalf("persisted daily after concurrent reset: ok=%v got=%+v", ok, gotD)
	}
}

func TestSpendCapBreakerSnapshotsLockFreeWhileLocationBlocks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	pricer := func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }
	lim := spendcap.New(
		spendcap.WithClock(func() time.Time { return now }),
		spendcap.WithPricer(pricer),
		spendcap.WithSafetyDailyCap(assistantwire.BudgetModeShadow, 5.0),
	)
	lim.RecordModelCall(context.Background(), "m1", "api", aiwire.Usage{InputTokens: 600_000}, false) // $6 -> StateDegraded

	// Block l.loc() while holding l.mu (simulates #18578 :fg PG saturation inside host.Location()).
	var blockFlag atomic.Bool
	inLoc := make(chan struct{})
	releaseLoc := make(chan struct{})
	lim.Configure(spendcap.WithLocation(func() *time.Location {
		if blockFlag.CompareAndSwap(true, false) {
			close(inLoc)
			<-releaseLoc
		}
		return time.UTC
	}))
	blockFlag.Store(true)
	snapDone := make(chan struct{})
	go func() {
		_ = lim.Snapshot()
		close(snapDone)
	}()
	<-inLoc

	// [B P1-2] BreakerSnapshots MUST return lock-free without deadlocking on l.mu!
	gotCh := make(chan []breakerreg.Snapshot, 1)
	go func() { gotCh <- lim.BreakerSnapshots(now) }()
	select {
	case bs := <-gotCh:
		if len(bs) != 1 || bs[0].State() != breakerreg.StateDegraded {
			t.Fatalf("lock-free BreakerSnapshots = %+v, want StateDegraded", bs)
		}
	case <-time.After(500 * time.Millisecond):
		close(releaseLoc)
		t.Fatal("BreakerSnapshots deadlocked on l.mu while l.loc() blocked!")
	}
	close(releaseLoc)
	<-snapDone
}

func TestSpendCapFlushFailureConcurrentWriteTryLockAndSetPolicyPersist(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	clk := &fakeClock{now: time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)}
	pricer := func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }
	ws := &memWindowStore{upsertErr: errors.New("transient pg err")}

	lim := spendcap.New(
		spendcap.WithClock(clk.Now),
		spendcap.WithPricer(pricer),
		spendcap.WithWindowStore(ws),
		spendcap.WithPersistInterval(10*time.Second),
	)
	if err := lim.HydrateWindows(ctx); err != nil {
		t.Fatal(err)
	}
	// [B P1-3a] Failed upsert must NOT advance lastPersistAt, so next call within interval retries immediately.
	lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // $1, fails upsert
	if ws.upserts.Load() != 0 {
		t.Fatalf("expected 0 successful upserts, got %d", ws.upserts.Load())
	}
	ws.mu.Lock()
	ws.upsertErr = nil
	ws.mu.Unlock()
	clk.Advance(time.Second)                                                         // still < 10s interval!
	lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // $2, retries immediately
	if ws.upserts.Load() == 0 {
		t.Fatal("failed persist must not advance lastPersistAt; expected immediate retry on recovery")
	}

	// [B P1-3b] Concurrent write during blocked upsert skips via TryLock AND remains dirty for next Flush.
	inUpsert := make(chan struct{})
	releaseUpsert := make(chan struct{})
	var blockedOnce atomic.Bool
	ws.mu.Lock()
	ws.onUpsert = func(u assistantwire.SpendingCapWindowUsage) {
		if u.Window == assistantwire.SpendingCapWindowDaily && blockedOnce.CompareAndSwap(false, true) {
			close(inUpsert)
			<-releaseUpsert
		}
	}
	ws.mu.Unlock()
	clk.Advance(20 * time.Second)
	call1Done := make(chan struct{})
	go func() {
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // $3, starts flush & blocks
		close(call1Done)
	}()
	<-inUpsert
	// Non-forced RecordModelCall must NOT block on persistMu (TryLock skips!).
	call2Done := make(chan struct{})
	go func() {
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // $4 while flush in flight
		close(call2Done)
	}()
	select {
	case <-call2Done:
	case <-time.After(500 * time.Millisecond):
		close(releaseUpsert)
		t.Fatal("non-forced maybePersist blocked on persistMu instead of TryLock")
	}
	close(releaseUpsert)
	<-call1Done
	ws.mu.Lock()
	ws.onUpsert = nil
	ws.mu.Unlock()
	if err := lim.Flush(ctx); err != nil {
		t.Fatalf("post-concurrent Flush: %v", err)
	}
	dStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	got, _, ok, _ := ws.LoadSpendCapWindow(ctx, assistantwire.SpendingCapWindowDaily, dStart)
	if !ok || got.EstimatedCostUSD < 3.99 {
		t.Fatalf("concurrent write during flush lost dirty bit: ok=%v got=%+v", ok, got)
	}

	// [B P1-3c] SetPolicy lowering cap below current spend immediately persists breached=true.
	upBefore := ws.upserts.Load()
	if err := lim.SetPolicy(assistantwire.SpendingCapPolicy{
		Enabled: true, Action: assistantwire.SpendingCapActionStop,
		Daily: assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(2.0)},
	}); err != nil {
		t.Fatal(err)
	}
	if ws.upserts.Load() <= upBefore {
		t.Fatal("SetPolicy changing breach state must trigger immediate persistence")
	}
}

func TestSpendCapSafetyEnvParsingConfigureReevalAndWarnOnlyNoticePersist(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	pricer := func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }

	cases := []struct {
		modeEnv string
		usdEnv  string
		spend   int
		wantSt  breakerreg.State
	}{
		{"", "", 11_000_000, breakerreg.StateDegraded},      // default shadow @ $100 -> $110 degraded
		{"enforce", "5", 600_000, breakerreg.StateOpen},     // enforce @ $5 -> $6 open
		{"off", "5", 600_000, breakerreg.StateClosed},       // off -> closed
		{"invalid", "5", 600_000, breakerreg.StateDegraded}, // invalid mode falls back to shadow
		{"enforce", "-5", 600_000, breakerreg.StateClosed},  // negative invalid -> default $100, $6 < $100 -> closed
		{"enforce", "NaN", 600_000, breakerreg.StateClosed},
		{"enforce", "Inf", 600_000, breakerreg.StateClosed},
		{"enforce", "abc", 600_000, breakerreg.StateClosed},
		{"enforce", "0", 600_000, breakerreg.StateClosed}, // 0 disables safety cap
	}
	for _, tc := range cases {
		t.Setenv("PERSONA_GLOBAL_DAILY_SPEND_CAP_MODE", tc.modeEnv)
		t.Setenv("PERSONA_GLOBAL_DAILY_SPEND_CAP_USD", tc.usdEnv)
		lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithPricer(pricer))
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: tc.spend}, false)
		if bs := lim.BreakerSnapshots(now); len(bs) != 1 || bs[0].State() != tc.wantSt {
			t.Fatalf("env mode=%q usd=%q breaker = %+v, want %v", tc.modeEnv, tc.usdEnv, bs, tc.wantSt)
		}
	}

	// [P2 #16a] Configure re-evaluates breach & safety state immediately.
	t.Setenv("PERSONA_GLOBAL_DAILY_SPEND_CAP_MODE", "shadow")
	t.Setenv("PERSONA_GLOBAL_DAILY_SPEND_CAP_USD", "100")
	limCfg := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithPricer(pricer))
	limCfg.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 600_000}, false) // $6
	limCfg.Configure(spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0))
	if bs := limCfg.BreakerSnapshots(now); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
		t.Fatalf("Configure must re-evaluate safety breaker, got %+v", bs)
	}

	// [P2 #16b] warn_only BeginModelCall and CheckModelCall persist ownerNotified=true even when blockErr == nil.
	dStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	for _, mode := range []string{"begin", "check"} {
		ws := &memWindowStore{}
		limW := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithPricer(pricer),
			spendcap.WithWindowStore(ws),
			spendcap.WithPersistInterval(time.Hour),
		)
		limW.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 600_000}, false) // $6 while policy disabled
		if err := limW.SetPolicy(assistantwire.SpendingCapPolicy{
			Enabled: true, Action: assistantwire.SpendingCapActionWarnOnly,
			Daily: assistantwire.SpendingCapWindowConfig{MaxCostUSD: floatPtr(5.0)},
		}); err != nil {
			t.Fatal(err)
		}
		if mode == "begin" {
			fin, err := limW.BeginModelCall(ctx, "m1", "api")
			if err != nil {
				t.Fatalf("warn_only BeginModelCall blocked: %v", err)
			}
			fin("m1", aiwire.Usage{}, false, false)
		} else {
			if err := limW.CheckModelCall(ctx, "m1", "api"); err != nil {
				t.Fatalf("warn_only CheckModelCall blocked: %v", err)
			}
		}
		got, _, ok, _ := ws.LoadSpendCapWindow(ctx, assistantwire.SpendingCapWindowDaily, dStart)
		if !ok || !got.OwnerNotified {
			t.Fatalf("warn_only %s must persist ownerNotified=true: ok=%v got=%+v", mode, ok, got)
		}
	}
}

func TestSpendCapLazyLocationInConfigureAndNilStoreHydrate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tokyo := time.FixedZone("UTC+9", 9*3600)
	// 2026-12-20 16:30 UTC is 2026-12-21 01:30 UTC+9, so daily bounds differ across timezones.
	now := time.Date(2026, 12, 20, 16, 30, 0, 0, time.UTC)
	wantTokyoStart := time.Date(2026, 12, 21, 0, 0, 0, 0, tokyo)
	pricer := func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }

	t.Run("configure and nil-store hydrate defer location callback until active use", func(t *testing.T) {
		var locCalls atomic.Int32
		lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithPricer(pricer))
		lim.Configure(
			spendcap.WithLocation(func() *time.Location {
				locCalls.Add(1)
				return tokyo
			}),
			spendcap.WithWindowStore(nil),
			spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
		)
		if got := locCalls.Load(); got != 0 {
			t.Fatalf("Configure invoked location callback %d times, want 0", got)
		}
		if err := lim.HydrateWindows(ctx); err != nil {
			t.Fatalf("nil-store HydrateWindows: %v", err)
		}
		if got := locCalls.Load(); got != 0 {
			t.Fatalf("nil-store HydrateWindows invoked location callback %d times, want 0", got)
		}

		// First active read triggers location resolution and rolls over to UTC+9 day boundary.
		snap := lim.Snapshot()
		if locCalls.Load() == 0 {
			t.Fatal("Snapshot did not invoke location callback")
		}
		if !snap.Daily.PeriodStart.Equal(wantTokyoStart) {
			t.Fatalf("Snapshot daily PeriodStart = %v, want %v", snap.Daily.PeriodStart, wantTokyoStart)
		}

		// CheckModelCall and RecordModelCall continue to resolve location normally.
		beforeCheck := locCalls.Load()
		if err := lim.CheckModelCall(ctx, "m1", "api"); err != nil {
			t.Fatalf("CheckModelCall: %v", err)
		}
		if locCalls.Load() <= beforeCheck {
			t.Fatal("CheckModelCall did not invoke location callback")
		}
		beforeRecord := locCalls.Load()
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false)
		if locCalls.Load() <= beforeRecord {
			t.Fatal("RecordModelCall did not invoke location callback")
		}
		if !lim.Snapshot().Daily.PeriodStart.Equal(wantTokyoStart) {
			t.Fatalf("RecordModelCall daily PeriodStart = %v, want %v", lim.Snapshot().Daily.PeriodStart, wantTokyoStart)
		}
	})

	t.Run("zero-value limiter configure skips location and publishes closed breaker", func(t *testing.T) {
		var locCalls atomic.Int32
		var lim spendcap.Limiter
		lim.Configure(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithLocation(func() *time.Location {
				locCalls.Add(1)
				return tokyo
			}),
			spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
		)
		if got := locCalls.Load(); got != 0 {
			t.Fatalf("zero-value Configure invoked location callback %d times, want 0", got)
		}
		if bs := lim.BreakerSnapshots(now); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
			t.Fatalf("zero-value breaker = %+v, want StateClosed", bs)
		}
	})

	t.Run("configure reevaluates safety breach without invoking location callback", func(t *testing.T) {
		var locCalls atomic.Int32
		lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithPricer(pricer))
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 600_000}, false) // $6
		lim.Configure(
			spendcap.WithLocation(func() *time.Location {
				locCalls.Add(1)
				return tokyo
			}),
			spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
		)
		if got := locCalls.Load(); got != 0 {
			t.Fatalf("Configure with existing usage invoked location callback %d times, want 0", got)
		}
		if bs := lim.BreakerSnapshots(now); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
			t.Fatalf("breaker after Configure = %+v, want StateOpen", bs)
		}
	})

	t.Run("non-nil store hydrate resolves location and rolls over before loading", func(t *testing.T) {
		var locCalls atomic.Int32
		ws := &memWindowStore{rows: map[string]assistantwire.SpendingCapWindowUsage{}}
		ws.rows[ws.key(assistantwire.SpendingCapWindowDaily, wantTokyoStart)] = assistantwire.SpendingCapWindowUsage{
			Window:           assistantwire.SpendingCapWindowDaily,
			PeriodStart:      wantTokyoStart,
			ResetsAt:         wantTokyoStart.AddDate(0, 0, 1),
			Calls:            3,
			EstimatedCostUSD: 6.0,
		}
		lim := spendcap.New(spendcap.WithClock(func() time.Time { return now }), spendcap.WithPricer(pricer))
		lim.Configure(
			spendcap.WithLocation(func() *time.Location {
				locCalls.Add(1)
				return tokyo
			}),
			spendcap.WithWindowStore(ws),
			spendcap.WithSafetyDailyCap(assistantwire.BudgetModeEnforce, 5.0),
		)
		if got := locCalls.Load(); got != 0 {
			t.Fatalf("Configure with WindowStore invoked location callback %d times, want 0", got)
		}
		if err := lim.HydrateWindows(ctx); err != nil {
			t.Fatalf("HydrateWindows: %v", err)
		}
		if got := locCalls.Load(); got == 0 {
			t.Fatal("non-nil store HydrateWindows did not invoke location callback")
		}
		if ws.loads.Load() != 2 {
			t.Fatalf("HydrateWindows loads = %d, want 2 (daily+monthly)", ws.loads.Load())
		}
		snap := lim.Snapshot()
		if !snap.Daily.PeriodStart.Equal(wantTokyoStart) || snap.Daily.Calls != 3 || snap.Daily.EstimatedCostUSD < 5.99 {
			t.Fatalf("hydrated UTC+9 daily window mismatch: %+v", snap.Daily)
		}
		if bs := lim.BreakerSnapshots(now); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
			t.Fatalf("post-hydrate breaker = %+v, want StateOpen", bs)
		}
	})
}

// taggedWindowStore is a comparable type whose interface field holds a func, so == on two of them panics (#36112).
type taggedWindowStore struct {
	spendcap.WindowStore
	tag any
}

func TestSpendCapWindowStoreSwapUncomparableValue(t *testing.T) {
	t.Parallel()
	ws := &memWindowStore{}
	st := taggedWindowStore{WindowStore: ws, tag: func() {}}
	lim := spendcap.New()
	lim.Configure(spendcap.WithWindowStore(st))
	lim.Configure(spendcap.WithWindowStore(st))
	lim.RecordModelCall(context.Background(), "m1", "api", aiwire.Usage{InputTokens: 10}, false)
	if err := lim.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if ws.upserts.Load() == 0 {
		t.Fatal("the swapped-in store received no writes")
	}
}

func TestSpendCapTrailingDebounceAndShutdownFlush(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	dayStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	pricer := func(string) *proto.ModelPrice { return &proto.ModelPrice{Input: 10.0} }

	t.Run("trailing debounce timer persists final update without another call", func(t *testing.T) {
		flushed := make(chan assistantwire.SpendingCapWindowUsage, 4)
		ws := &memWindowStore{
			onUpsert: func(u assistantwire.SpendingCapWindowUsage) {
				if u.Window == assistantwire.SpendingCapWindowDaily && u.Calls == 2 && u.EstimatedCostUSD >= 2.99 {
					select {
					case flushed <- u:
					default:
					}
				}
			},
		}
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithPricer(pricer),
			spendcap.WithWindowStore(ws),
			spendcap.WithPersistInterval(60*time.Millisecond),
		)
		t.Cleanup(func() { _ = lim.Shutdown(ctx) })
		if err := lim.HydrateWindows(ctx); err != nil {
			t.Fatal(err)
		}
		// 1st call flushes immediately (lastPersistAt was zero).
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // $1
		if ws.upserts.Load() == 0 {
			t.Fatal("expected initial upsert on 1st call")
		}
		// 2nd call arrives inside the 60ms debounce window; no 3rd call ever arrives.
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 200_000}, false) // total $3
		select {
		case <-flushed:
		case <-time.After(1 * time.Second):
			got, _, ok, _ := ws.LoadSpendCapWindow(ctx, assistantwire.SpendingCapWindowDaily, dayStart)
			t.Fatalf("trailing debounce timer did not persist final debounced update: ok=%v got=%+v", ok, got)
		}
	})

	t.Run("Shutdown flushes final debounced update before exit across restart", func(t *testing.T) {
		ws := &memWindowStore{}
		l1 := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithPricer(pricer),
			spendcap.WithWindowStore(ws),
			spendcap.WithPersistInterval(time.Hour),
		)
		if err := l1.HydrateWindows(ctx); err != nil {
			t.Fatal(err)
		}
		l1.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // immediate
		l1.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 400_000}, false) // debounced
		if err := l1.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown: %v", err)
		}
		// Restarted limiter hydrates exact total ($5, 2 calls) from WindowStore.
		l2 := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithPricer(pricer),
			spendcap.WithWindowStore(ws),
		)
		t.Cleanup(func() { _ = l2.Shutdown(ctx) })
		if err := l2.HydrateWindows(ctx); err != nil {
			t.Fatalf("restarted HydrateWindows: %v", err)
		}
		snap := l2.Snapshot()
		if snap.Daily.Calls != 2 || snap.Daily.TotalTokens != 500_000 || snap.Daily.EstimatedCostUSD < 4.99 {
			t.Fatalf("restarted snapshot lost debounced update: %+v", snap.Daily)
		}

		// Late writes after Shutdown must NOT touch WindowStore or spawn timers.
		upsertsBefore := ws.upserts.Load()
		l1.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false)
		if ws.upserts.Load() != upsertsBefore {
			t.Fatalf("post-Shutdown write leaked to WindowStore: before=%d after=%d", upsertsBefore, ws.upserts.Load())
		}
		// Re-configuring a fresh WindowStore resets persistClosed and resumes persistence.
		ws2 := &memWindowStore{}
		l1.Configure(spendcap.WithWindowStore(ws2))
		if err := l1.FlushWithTimeout(-1); err != nil {
			t.Fatalf("FlushWithTimeout(-1) after re-configure: %v", err)
		}
		if ws2.upserts.Load() == 0 {
			t.Fatal("expected WithWindowStore(nonNil) to re-enable persistence after Shutdown")
		}
		if err := l1.ShutdownWithTimeout(0); err != nil {
			t.Fatalf("ShutdownWithTimeout(0): %v", err)
		}
	})

	t.Run("transient DB error during trailing persist re-arms retry and succeeds on recovery", func(t *testing.T) {
		var attempts atomic.Int32
		recovered := make(chan assistantwire.SpendingCapWindowUsage, 4)
		ws := &memWindowStore{}
		ws.onUpsert = func(u assistantwire.SpendingCapWindowUsage) {
			if u.Window == assistantwire.SpendingCapWindowDaily && u.Calls == 2 {
				if attempts.Add(1) == 1 {
					// Attempt 1 sees the pre-armed upsertErr (captured before onUpsert) and fails;
					// clear upsertErr now so the re-armed trailing retry succeeds.
					ws.mu.Lock()
					ws.upsertErr = nil
					ws.mu.Unlock()
					return
				}
				select {
				case recovered <- u:
				default:
				}
			}
		}
		lim := spendcap.New(
			spendcap.WithClock(func() time.Time { return now }),
			spendcap.WithPricer(pricer),
			spendcap.WithWindowStore(ws),
			spendcap.WithPersistInterval(25*time.Millisecond),
		)
		t.Cleanup(func() { _ = lim.Shutdown(ctx) })
		if err := lim.HydrateWindows(ctx); err != nil {
			t.Fatal(err)
		}
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 100_000}, false) // immediate
		ws.mu.Lock()
		ws.upsertErr = errors.New("transient pg connection reset")
		ws.mu.Unlock()
		lim.RecordModelCall(ctx, "m1", "api", aiwire.Usage{InputTokens: 200_000}, false) // debounced -> fails once, then retries!
		select {
		case <-recovered:
		case <-time.After(2 * time.Second):
			t.Fatalf("trailing retry did not recover after transient DB error (attempts=%d)", attempts.Load())
		}
		if got := attempts.Load(); got < 2 {
			t.Fatalf("expected >= 2 upsert attempts across retry, got %d", got)
		}
	})
}

func TestInflightCallCapSaturationDoesNotLatchFalseBreach(t *testing.T) {
	t.Parallel()

	clk := &fakeClock{now: time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)}
	ws := &memWindowStore{}
	var noticeMu sync.Mutex
	var notices []assistantwire.SpendingCapNotice

	lim := spendcap.New(
		spendcap.WithClock(clk.Now),
		spendcap.WithWindowStore(ws),
		spendcap.WithPersistInterval(10*time.Second),
		spendcap.WithNotify(func(_ context.Context, n assistantwire.SpendingCapNotice) {
			noticeMu.Lock()
			notices = append(notices, n)
			noticeMu.Unlock()
		}),
		spendcap.WithPolicy(assistantwire.SpendingCapPolicy{
			Enabled: true,
			Action:  assistantwire.SpendingCapActionStop,
			Daily:   assistantwire.SpendingCapWindowConfig{MaxCalls: int64Ptr(1)},
		}),
	)
	t.Cleanup(func() { _ = lim.Shutdown(context.Background()) })

	ctx := spendcap.WithCaller(context.Background(), assistantwire.SpendingCapCallerBackground, "worker")

	// Caller 1 reserves the single available call slot.
	finish1, err := lim.BeginModelCall(ctx, "gpt-5", "model_api")
	if err != nil {
		t.Fatalf("caller 1 BeginModelCall = %v, want nil", err)
	}

	// While Caller 1 is in flight, Caller 2 must still be rejected to prevent overshooting MaxCalls.
	if _, err := lim.BeginModelCall(ctx, "gpt-5", "model_api"); !spendcap.IsExceeded(err) {
		t.Fatalf("caller 2 BeginModelCall = %v, want ExceededError", err)
	}

	// Caller 1 aborts before running (ran=false): no call completed, so the window must not be breached,
	// no owner alert should have been sent, nothing should be persisted, and the breaker must be closed.
	finish1("gpt-5", aiwire.Usage{}, false, false)

	noticeMu.Lock()
	gotNotices := len(notices)
	noticeMu.Unlock()
	if gotNotices != 0 {
		t.Fatalf("tentative in-flight rejection emitted %d owner notices, want 0", gotNotices)
	}
	if snap := lim.Snapshot(); snap.Daily.Breached || snap.Daily.OwnerNotified || snap.Daily.Calls != 0 {
		t.Fatalf("aborted call left stale breach state: %+v", snap.Daily)
	}
	if ws.upserts.Load() != 0 {
		t.Fatalf("tentative in-flight rejection persisted %d times, want 0", ws.upserts.Load())
	}
	if bs := lim.BreakerSnapshots(clk.Now()); len(bs) != 1 || bs[0].State() != breakerreg.StateClosed {
		t.Fatalf("breaker after aborted call = %+v, want StateClosed", bs)
	}

	// A subsequent call is admitted and actually completes (ran=true), crossing MaxCalls for real.
	finish2, err := lim.BeginModelCall(ctx, "gpt-5", "model_api")
	if err != nil {
		t.Fatalf("caller 3 BeginModelCall = %v, want nil", err)
	}
	finish2("gpt-5", aiwire.Usage{InputTokens: 10, OutputTokens: 5}, true, false)

	noticeMu.Lock()
	finalNotices := append([]assistantwire.SpendingCapNotice(nil), notices...)
	noticeMu.Unlock()
	if len(finalNotices) != 1 || finalNotices[0].UsedCalls != 1 {
		t.Fatalf("notices after real breach = %+v, want 1 notice with UsedCalls=1", finalNotices)
	}
	if snap := lim.Snapshot(); !snap.Daily.Breached || !snap.Daily.OwnerNotified || snap.Daily.Calls != 1 {
		t.Fatalf("snapshot after real breach = %+v, want breached=true notified=true calls=1", snap.Daily)
	}
	if bs := lim.BreakerSnapshots(clk.Now()); len(bs) != 1 || bs[0].State() != breakerreg.StateOpen {
		t.Fatalf("breaker after real breach = %+v, want StateOpen", bs)
	}
}

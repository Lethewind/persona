package spendcap

import (
	"cmp"
	"context"
	"errors"
	"math"
	"os"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
)

const (
	DefaultSafetyDailyCapUSD = 100.0
	defaultPersistInterval   = 2 * time.Second
)

type WindowStore interface {
	LoadSpendCapWindow(ctx context.Context, window string, periodStart time.Time) (assistantwire.SpendingCapWindowUsage, time.Time, bool, error)
	UpsertSpendCapWindow(ctx context.Context, usage assistantwire.SpendingCapWindowUsage) error
}

type UsageObserver func(ctx context.Context, model, source string, usage aiwire.Usage, costUSD float64)

type breakerEntry struct {
	window      string
	periodStart time.Time
	resetsAt    time.Time
	state       breakerreg.State
	since       time.Time
	reason      string
}

type breakerCache struct {
	entries []breakerEntry
	clock   func() time.Time
}

func sameWindowStore(a, b WindowStore) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	return ta == tb && reflect.ValueOf(a).Comparable() && a == b
}

func (w windowState) hasUsage() bool {
	return w.calls > 0 || w.modelCalls > 0 || w.agentRuns > 0 ||
		w.inputTokens > 0 || w.outputTokens > 0 || w.cacheReadTokens > 0 || w.cacheWriteTokens > 0 ||
		w.totalTokens > 0 || w.estimatedCostUSD > 0 || w.breached || w.ownerNotified
}

func (w windowState) isHydratedFor(storeGen uint64) bool {
	return storeGen > 0 && w.hydratedGen == storeGen && !w.periodStart.IsZero() && w.hydratedStart.Equal(w.periodStart)
}

func (w windowState) isDirty() bool { return w.dirtyGen != w.persistedGen }

func WithWindowStore(st WindowStore) Option {
	return func(l *Limiter) {
		if sameWindowStore(l.windowStore, st) {
			return
		}
		l.windowStore = st
		l.storeGen++
		l.lastPersistAt = time.Time{}
		l.stopPersistTimerLocked()
		l.daily.hydratedGen, l.daily.hydratedStart = 0, time.Time{}
		l.monthly.hydratedGen, l.monthly.hydratedStart = 0, time.Time{}
		if st != nil {
			l.persistClosed = false
			if l.daily.hasUsage() {
				l.daily.dirtyGen++
			}
			if l.monthly.hasUsage() {
				l.monthly.dirtyGen++
			}
		}
	}
}
func WithPersistInterval(d time.Duration) Option {
	return func(l *Limiter) { l.persistInterval, l.persistIntervalSet = d, true }
}
func WithUsageObserver(fn UsageObserver) Option { return func(l *Limiter) { l.usageObserver = fn } }
func WithSafetyDailyCap(mode assistantwire.BudgetMode, maxCostUSD float64) Option {
	return func(l *Limiter) { l.setSafetyDailyCapLocked(mode, maxCostUSD) }
}

func (l *Limiter) SetSafetyDailyCap(mode assistantwire.BudgetMode, maxCostUSD float64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.rolloverLocked(now)
	l.setSafetyDailyCapLocked(mode, maxCostUSD)
	l.evalSafetyDailyLocked(now)
	l.publishBreakerLocked()
}

func (l *Limiter) setSafetyDailyCapLocked(mode assistantwire.BudgetMode, maxCostUSD float64) {
	switch strings.ToLower(strings.TrimSpace(string(mode))) {
	case string(assistantwire.BudgetModeEnforce):
		l.safetyMode = assistantwire.BudgetModeEnforce
	case string(assistantwire.BudgetModeOff):
		l.safetyMode = assistantwire.BudgetModeOff
	default:
		l.safetyMode = assistantwire.BudgetModeShadow
	}
	if math.IsNaN(maxCostUSD) || math.IsInf(maxCostUSD, 0) || maxCostUSD < 0 {
		maxCostUSD = 0
	}
	l.safetyDailyUSD = maxCostUSD
}

func (l *Limiter) applySafetyEnvLocked() {
	usd := DefaultSafetyDailyCapUSD
	if raw := strings.TrimSpace(os.Getenv("PERSONA_GLOBAL_DAILY_SPEND_CAP_USD")); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0 {
			usd = v
		}
	}
	l.setSafetyDailyCapLocked(assistantwire.BudgetMode(os.Getenv("PERSONA_GLOBAL_DAILY_SPEND_CAP_MODE")), usd)
}

func (l *Limiter) clearSafetyStateLocked() {
	l.safetyWouldTrip, l.safetySince, l.safetyReason = false, time.Time{}, ""
}

func (l *Limiter) evalSafetyDailyLocked(now time.Time) bool {
	if l.policy.Enabled || l.safetyMode == assistantwire.BudgetModeOff || l.safetyDailyUSD <= 0 || l.daily.estimatedCostUSD < l.safetyDailyUSD {
		l.clearSafetyStateLocked()
		return false
	}
	just := !l.safetyWouldTrip
	l.safetyWouldTrip, l.safetySince = true, cmp.Or(l.safetySince, now.UTC())
	l.safetyReason = string(l.safetyMode) + ":" + assistantwire.SpendingCapMetricCostUSD
	return just
}

func (l *Limiter) admitSafetyLocked(now time.Time, priority, source string) *ExceededError {
	l.evalSafetyDailyLocked(now)
	if !l.safetyWouldTrip || l.safetyMode != assistantwire.BudgetModeEnforce || priority == assistantwire.SpendingCapPriorityP0 {
		return nil
	}
	capUSD := l.safetyDailyUSD
	return buildExceededError(&l.daily, assistantwire.SpendingCapWindowConfig{MaxCostUSD: &capUSD}, assistantwire.SpendingCapMetricCostUSD, assistantwire.SpendingCapActionStop, source)
}

func (l *Limiter) HydrateWindows(ctx context.Context) error {
	l.persistMu.Lock()
	defer l.persistMu.Unlock()
	return l.hydrateLocked(ctx)
}

// hydrateLocked loads any unhydrated daily/monthly window for the current storeGen
// and additively merges pre-hydrate in-memory increments onto the PG baseline.
// Caller must hold l.persistMu.
func (l *Limiter) hydrateLocked(ctx context.Context) error {
	l.mu.Lock()
	st, storeGen := l.windowStore, l.storeGen
	if st == nil {
		// Return before rolloverLocked so nil-store hydration stays a no-op
		// and does not invoke the location callback during startup wiring.
		l.publishBreakerLocked()
		l.mu.Unlock()
		return nil
	}
	now := l.now()
	l.rolloverLocked(now)
	ws := [2]*windowState{&l.daily, &l.monthly}
	var need [2]bool
	var starts [2]time.Time
	var resetGens [2]uint64
	anyNeed := false
	for i, w := range ws {
		if !w.isHydratedFor(storeGen) {
			need[i], starts[i], resetGens[i], anyNeed = true, w.periodStart, w.resetGen, true
		}
	}
	l.mu.Unlock()
	if !anyNeed {
		return nil
	}

	names := [2]string{assistantwire.SpendingCapWindowDaily, assistantwire.SpendingCapWindowMonthly}
	var recs [2]assistantwire.SpendingCapWindowUsage
	var upds [2]time.Time
	var oks [2]bool
	for i, name := range names {
		if !need[i] {
			continue
		}
		var err error
		if recs[i], upds[i], oks[i], err = st.LoadSpendCapWindow(ctx, name, starts[i]); err != nil {
			return err
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	now = l.now()
	l.rolloverLocked(now)
	if l.storeGen != storeGen {
		return nil
	}
	ws = [2]*windowState{&l.daily, &l.monthly}
	for i, w := range ws {
		if !need[i] || !w.periodStart.Equal(starts[i]) || w.isHydratedFor(storeGen) || w.resetGen != resetGens[i] {
			continue
		}
		w.hydratedGen, w.hydratedStart = storeGen, starts[i]
		if !oks[i] || !w.periodStart.Equal(recs[i].PeriodStart) {
			continue
		}
		r := recs[i]
		hadLocal := w.hasUsage()
		w.calls += r.Calls
		w.modelCalls += r.ModelCalls
		w.agentRuns += r.AgentRuns
		w.inputTokens += r.InputTokens
		w.outputTokens += r.OutputTokens
		w.cacheReadTokens += r.CacheReadTokens
		w.cacheWriteTokens += r.CacheWriteTokens
		w.totalTokens += r.TotalTokens
		w.estimatedCostUSD += r.EstimatedCostUSD
		if r.Breached {
			w.breached, w.breachMetric = true, cmp.Or(w.breachMetric, r.BreachMetric)
			if w.breachedAt.IsZero() {
				w.breachedAt = upds[i].UTC()
				if r.OwnerNotifiedAt != nil {
					w.breachedAt = r.OwnerNotifiedAt.UTC()
				}
			}
		}
		if r.OwnerNotified {
			w.ownerNotified = true
			if w.ownerNotifiedAt == nil && r.OwnerNotifiedAt != nil {
				ts := r.OwnerNotifiedAt.UTC()
				w.ownerNotifiedAt = &ts
			}
		}
		if hadLocal {
			w.dirtyGen++
		} else {
			w.persistedGen = w.dirtyGen
		}
	}
	prevDB, prevDM := l.daily.breached, l.daily.breachMetric
	prevMB, prevMM := l.monthly.breached, l.monthly.breachMetric
	l.refreshBreachStateLocked()
	if l.daily.breached != prevDB || l.daily.breachMetric != prevDM {
		l.daily.dirtyGen++
	}
	if l.monthly.breached != prevMB || l.monthly.breachMetric != prevMM {
		l.monthly.dirtyGen++
	}
	l.evalSafetyDailyLocked(now)
	l.publishBreakerLocked()
	return nil
}

func (l *Limiter) Flush(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.persistMu.Lock()
	defer l.persistMu.Unlock()
	return l.flushLocked(ctx)
}

// FlushWithTimeout synchronously flushes dirty spendcap windows with a detached timeout context.
func (l *Limiter) FlushWithTimeout(timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return l.Flush(ctx)
}

// Shutdown stops any pending trailing debounce timer and synchronously flushes
// remaining dirty spendcap windows to the configured WindowStore so final usage
// updates are never lost on process exit.
func (l *Limiter) Shutdown(ctx context.Context) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	l.persistClosed = true
	l.stopPersistTimerLocked()
	l.mu.Unlock()
	return l.Flush(ctx)
}

// ShutdownWithTimeout stops any pending trailing debounce timer and flushes with a bounded timeout.
func (l *Limiter) ShutdownWithTimeout(timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return l.Shutdown(ctx)
}

type pendingWindowSnap struct {
	idx         int
	snap        assistantwire.SpendingCapWindowUsage
	dirtyGen    uint64
	periodStart time.Time
}

// flushLocked persists dirty windows, hydrating any unhydrated dirty window first so PG history is never wiped.
// Caller must hold l.persistMu.
func (l *Limiter) flushLocked(ctx context.Context) error {
	for attempt := 0; attempt < 2; attempt++ {
		l.mu.Lock()
		l.stopPersistTimerLocked()
		st, storeGen := l.windowStore, l.storeGen
		if st == nil {
			l.mu.Unlock()
			return nil
		}
		now := l.now()
		l.rolloverLocked(now)
		l.publishBreakerLocked()
		needHydrate := (l.daily.isDirty() && !l.daily.isHydratedFor(storeGen)) ||
			(l.monthly.isDirty() && !l.monthly.isHydratedFor(storeGen))
		if needHydrate {
			l.mu.Unlock()
			if err := l.hydrateLocked(ctx); err != nil {
				return err
			}
			continue
		}
		var toWrite []pendingWindowSnap
		for i, w := range [2]*windowState{&l.daily, &l.monthly} {
			if w.isDirty() {
				toWrite = append(toWrite, pendingWindowSnap{idx: i, snap: w.snapshot(), dirtyGen: w.dirtyGen, periodStart: w.periodStart})
			}
		}
		l.mu.Unlock()
		if len(toWrite) == 0 {
			return nil
		}
		for _, item := range toWrite {
			if err := st.UpsertSpendCapWindow(ctx, item.snap); err != nil {
				return err
			}
			l.mu.Lock()
			if l.storeGen == storeGen {
				ws := [2]*windowState{&l.daily, &l.monthly}
				w := ws[item.idx]
				if w.periodStart.Equal(item.periodStart) && w.persistedGen < item.dirtyGen {
					w.persistedGen = item.dirtyGen
				}
			}
			l.mu.Unlock()
		}
		l.mu.Lock()
		if l.storeGen == storeGen {
			l.lastPersistAt = l.now()
			if l.hasDirtyLocked() && !l.persistClosed {
				l.scheduleTrailingPersistLocked(l.lastPersistAt, false)
			}
		}
		l.mu.Unlock()
		return nil
	}
	return errors.New("spendcap: window hydration did not stabilize before flush")
}

func (l *Limiter) hasDirtyLocked() bool {
	return l.daily.isDirty() || l.monthly.isDirty()
}

func (l *Limiter) persistIntervalLocked() time.Duration {
	if l.persistIntervalSet {
		return l.persistInterval
	}
	return defaultPersistInterval
}

func (l *Limiter) stopPersistTimerLocked() {
	l.persistTimerGen++
	if l.persistTimer != nil {
		l.persistTimer.Stop()
		l.persistTimer = nil
	}
}

func (l *Limiter) scheduleTrailingPersistLocked(now time.Time, retryAfterErr bool) {
	if l.windowStore == nil || l.persistClosed || !l.hasDirtyLocked() || l.persistTimer != nil {
		return
	}
	interval := l.persistIntervalLocked()
	delay := interval
	if retryAfterErr {
		if delay <= 0 {
			delay = 100 * time.Millisecond
		}
	} else if interval <= 0 {
		delay = 10 * time.Millisecond
	} else if !l.lastPersistAt.IsZero() {
		rem := interval - now.Sub(l.lastPersistAt)
		if rem <= 0 {
			delay = min(interval, 50*time.Millisecond)
		} else {
			delay = rem
		}
	}
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	l.persistTimerGen++
	gen := l.persistTimerGen
	l.persistTimer = time.AfterFunc(delay, func() {
		l.runTrailingPersist(gen)
	})
}

func (l *Limiter) runTrailingPersist(gen uint64) {
	l.mu.Lock()
	if l.persistTimerGen != gen {
		l.mu.Unlock()
		return
	}
	l.persistTimer = nil
	if l.persistClosed || l.windowStore == nil || !l.hasDirtyLocked() {
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()
	l.maybePersist(context.Background(), true)
}

func (l *Limiter) persistDueLocked(now time.Time) bool {
	interval := l.persistIntervalLocked()
	return interval <= 0 || l.lastPersistAt.IsZero() || now.Sub(l.lastPersistAt) >= interval
}

func (l *Limiter) maybePersist(ctx context.Context, force bool) {
	l.mu.Lock()
	now := l.now()
	if l.persistClosed || l.windowStore == nil || !l.hasDirtyLocked() {
		l.mu.Unlock()
		return
	}
	if !force && !l.persistDueLocked(now) {
		l.scheduleTrailingPersistLocked(now, false)
		l.mu.Unlock()
		return
	}
	l.mu.Unlock()

	if force {
		l.persistMu.Lock()
	} else if !l.persistMu.TryLock() {
		l.mu.Lock()
		if !l.persistClosed && l.windowStore != nil && l.hasDirtyLocked() {
			l.scheduleTrailingPersistLocked(l.now(), false)
		}
		l.mu.Unlock()
		return
	}
	defer l.persistMu.Unlock()

	l.mu.Lock()
	now = l.now()
	if l.persistClosed || l.windowStore == nil || !l.hasDirtyLocked() {
		l.mu.Unlock()
		return
	}
	if !force && !l.persistDueLocked(now) {
		l.scheduleTrailingPersistLocked(now, false)
		l.mu.Unlock()
		return
	}
	logf := l.logf
	l.mu.Unlock()

	pCtx, cancel := context.WithTimeout(context.WithoutCancel(cmp.Or(ctx, context.Background())), 5*time.Second)
	defer cancel()
	if err := l.flushLocked(pCtx); err != nil {
		if logf != nil {
			logf("spendcap: persist windows: %v", err)
		}
		l.mu.Lock()
		if !l.persistClosed && l.windowStore != nil && l.hasDirtyLocked() {
			l.scheduleTrailingPersistLocked(l.now(), true)
		}
		l.mu.Unlock()
	}
}

func (l *Limiter) publishBreakerLocked() {
	var entries []breakerEntry
	if l.policy.Enabled {
		for _, w := range [2]*windowState{&l.daily, &l.monthly} {
			if w.periodStart.IsZero() || !w.breached {
				continue
			}
			st := breakerreg.StateOpen
			if l.policy.Action == assistantwire.SpendingCapActionWarnOnly {
				st = breakerreg.StateDegraded
			}
			since := w.breachedAt
			if since.IsZero() && w.ownerNotifiedAt != nil {
				since = *w.ownerNotifiedAt
			}
			entries = append(entries, breakerEntry{
				window:      w.name,
				periodStart: w.periodStart,
				resetsAt:    w.resetsAt,
				state:       st,
				since:       since,
				reason:      cmp.Or(l.policy.Action, assistantwire.SpendingCapActionStop) + ":" + cmp.Or(w.breachMetric, "limit"),
			})
		}
	} else if !l.daily.periodStart.IsZero() && l.safetyWouldTrip && l.safetyMode != assistantwire.BudgetModeOff && l.safetyDailyUSD > 0 {
		st := breakerreg.StateDegraded
		if l.safetyMode == assistantwire.BudgetModeEnforce {
			st = breakerreg.StateOpen
		}
		entries = append(entries, breakerEntry{
			window:      assistantwire.SpendingCapWindowDaily,
			periodStart: l.daily.periodStart,
			resetsAt:    l.daily.resetsAt,
			state:       st,
			since:       l.safetySince,
			reason:      l.safetyReason,
		})
	}
	l.breakerSnap.Store(&breakerCache{entries: entries, clock: l.clock})
}

func (l *Limiter) BreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	if l == nil {
		return breakerreg.SummarizeClosed("spendcap.global_daily", nil, breakerreg.DefaultMaxActive)
	}
	cache := l.breakerSnap.Load()
	if cache == nil || len(cache.entries) == 0 {
		return breakerreg.SummarizeClosed("spendcap.global_daily", nil, breakerreg.DefaultMaxActive)
	}
	if now.IsZero() {
		if cache.clock != nil {
			now = cache.clock()
		} else {
			now = time.Now()
		}
	}
	var active []breakerreg.Snapshot
	for _, e := range cache.entries {
		if e.periodStart.IsZero() || !now.Before(e.resetsAt) {
			continue
		}
		active = append(active, breakerreg.NewSnapshot("spendcap.global_daily", e.window, e.state, e.since, e.reason))
	}
	return breakerreg.SummarizeClosed("spendcap.global_daily", active, breakerreg.DefaultMaxActive)
}

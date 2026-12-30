package spendcap

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Option configures a Limiter created by New.
type Option func(*Limiter)

// WithClock sets the clock function used for window boundaries and timestamps (default time.Now).
func WithClock(fn func() time.Time) Option {
	return func(l *Limiter) {
		if fn != nil {
			l.clock = fn
		}
	}
}

// WithLocation sets the timezone resolver for daily/monthly calendar boundaries (default UTC).
func WithLocation(fn func() *time.Location) Option {
	return func(l *Limiter) {
		if fn != nil {
			l.location = fn
		}
	}
}

// WithPricer sets the model reference-price lookup used to estimate USD spend from token counts.
func WithPricer(fn func(model string) *proto.ModelPrice) Option {
	return func(l *Limiter) {
		l.price = fn
	}
}

// WithNotify sets the owner notification callback invoked at most once per breached window.
func WithNotify(fn func(context.Context, assistantwire.SpendingCapNotice)) Option {
	return func(l *Limiter) {
		l.onNotify = fn
	}
}

// WithLogf sets an optional logger for cap breach and policy updates.
func WithLogf(fn func(string, ...any)) Option {
	return func(l *Limiter) {
		l.logf = fn
	}
}

// WithPolicy sets the initial spending cap policy (validated; invalid policy is ignored).
func WithPolicy(p assistantwire.SpendingCapPolicy) Option {
	return func(l *Limiter) {
		if normalized, err := ValidatePolicy(p); err == nil {
			l.policy = normalized
		}
	}
}

type windowState struct {
	name             string
	periodStart      time.Time
	resetsAt         time.Time
	calls            int64
	inflightCalls    int64
	inflightGen      uint64
	modelCalls       int64
	agentRuns        int64
	inputTokens      int64
	outputTokens     int64
	cacheReadTokens  int64
	cacheWriteTokens int64
	totalTokens      int64
	estimatedCostUSD float64
	costComp         float64
	breached         bool
	breachMetric     string
	breachedAt       time.Time
	ownerNotified    bool
	ownerNotifiedAt  *time.Time
	hydratedGen      uint64
	hydratedStart    time.Time
	resetGen         uint64
	dirtyGen         uint64
	persistedGen     uint64
}

// Limiter tracks cumulative model and Agent usage across daily and monthly
// calendar windows and enforces the configured SpendingCapPolicy.
type Limiter struct {
	mu                 sync.Mutex
	clock              func() time.Time
	location           func() *time.Location
	price              func(model string) *proto.ModelPrice
	onNotify           func(context.Context, assistantwire.SpendingCapNotice)
	logf               func(string, ...any)
	policy             assistantwire.SpendingCapPolicy
	daily              windowState
	monthly            windowState
	bySource           map[string]assistantwire.SpendingCapSourceUsage
	updatedAt          time.Time
	windowStore        WindowStore
	storeGen           uint64
	persistMu          sync.Mutex
	persistInterval    time.Duration
	persistIntervalSet bool
	lastPersistAt      time.Time
	persistTimer       *time.Timer
	persistTimerGen    uint64
	timerInterval      time.Duration
	persistClosed      bool
	leaseLost          error
	leaseRetry         windowRetry
	stopLeaseWait      chan struct{}
	usageObserver      UsageObserver
	safetyMode         assistantwire.BudgetMode
	safetyDailyUSD     float64
	safetyWouldTrip    bool
	safetySince        time.Time
	safetyReason       string
	breakerSnap        atomic.Pointer[breakerCache]
}

// New constructs a Limiter with the supplied options. By default the policy is
// disabled until configured via SetPolicy, WithPolicy, or LoadPolicy.
func New(opts ...Option) *Limiter {
	l := &Limiter{
		clock:    time.Now,
		location: func() *time.Location { return time.UTC },
		policy:   assistantwire.SpendingCapPolicy{Action: assistantwire.SpendingCapActionStop},
		daily:    windowState{name: assistantwire.SpendingCapWindowDaily},
		monthly:  windowState{name: assistantwire.SpendingCapWindowMonthly},
		bySource: map[string]assistantwire.SpendingCapSourceUsage{},
	}
	l.applySafetyEnvLocked()
	for _, opt := range opts {
		if opt != nil {
			opt(l)
		}
	}
	now := l.now()
	l.rolloverLocked(now)
	l.refreshBreachStateLocked()
	l.evalSafetyDailyLocked(now)
	l.updatedAt = now
	l.publishBreakerLocked()
	return l
}

// Configure updates runtime dependencies (pricer, location, notifier, logger)
// on an existing Limiter (such as Default()) safely under lock.
func (l *Limiter) Configure(opts ...Option) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, opt := range opts {
		if opt != nil {
			opt(l)
		}
	}
	// Avoid rolloverLocked here: invoking l.loc() during constructor wiring
	// can read host configuration before startup or tests seed it. Active
	// read, write, policy, and non-nil-store hydration paths roll over on use.
	now := l.now()
	l.refreshBreachStateLocked()
	l.evalSafetyDailyLocked(now)
	l.publishBreakerLocked()
}

// Policy returns a copy of the active spending cap policy.
func (l *Limiter) Policy() assistantwire.SpendingCapPolicy {
	l.mu.Lock()
	defer l.mu.Unlock()
	return clonePolicy(l.policy)
}

// SetPolicy validates and applies p. Raising a cap above current spend clears
// the window's breached flag while preserving accumulated usage counters.
func (l *Limiter) SetPolicy(p assistantwire.SpendingCapPolicy) error {
	normalized, err := ValidatePolicy(p)
	if err != nil {
		return err
	}
	l.mu.Lock()
	now := l.now()
	l.rolloverLocked(now)
	prevDB, prevDM := l.daily.breached, l.daily.breachMetric
	prevMB, prevMM := l.monthly.breached, l.monthly.breachMetric
	l.policy = normalized
	l.refreshBreachStateLocked()
	l.evalSafetyDailyLocked(now)
	dailyChanged := l.daily.breached != prevDB || l.daily.breachMetric != prevDM
	monthlyChanged := l.monthly.breached != prevMB || l.monthly.breachMetric != prevMM
	if dailyChanged {
		l.daily.dirtyGen++
	}
	if monthlyChanged {
		l.monthly.dirtyGen++
	}
	l.updatedAt = now
	l.publishBreakerLocked()
	if !dailyChanged && !monthlyChanged {
		l.scheduleTrailingPersistLocked(now, false)
	}
	l.mu.Unlock()
	if dailyChanged || monthlyChanged {
		l.maybePersist(context.Background(), true)
	}
	return nil
}

// Reset clears counters and notification latches for window ("daily", "monthly",
// or "all"/"").
func (l *Limiter) Reset(window string) {
	l.mu.Lock()
	now := l.now()
	l.rolloverLocked(now)
	explicitReset := func(w *windowState, start, end time.Time) {
		l.resetWindowLocked(w, start, end)
		w.resetGen++
		w.hydratedGen = l.storeGen
		w.hydratedStart = start
		w.dirtyGen++
	}
	switch window {
	case assistantwire.SpendingCapWindowDaily:
		dStart, dEnd := dailyBounds(now, l.loc())
		explicitReset(&l.daily, dStart, dEnd)
		l.clearSafetyStateLocked()
		clear(l.bySource)
	case assistantwire.SpendingCapWindowMonthly:
		mStart, mEnd := monthlyBounds(now, l.loc())
		explicitReset(&l.monthly, mStart, mEnd)
	default:
		dStart, dEnd := dailyBounds(now, l.loc())
		mStart, mEnd := monthlyBounds(now, l.loc())
		explicitReset(&l.daily, dStart, dEnd)
		explicitReset(&l.monthly, mStart, mEnd)
		l.clearSafetyStateLocked()
		clear(l.bySource)
	}
	l.updatedAt = now
	l.publishBreakerLocked()
	l.mu.Unlock()
	l.maybePersist(context.Background(), true)
}

// Snapshot returns the current policy, daily/monthly window usage, and
// daily per-source breakdown after rolling over any expired windows.
func (l *Limiter) Snapshot() assistantwire.SpendingCapSnapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.rolloverLocked(now)
	l.refreshBreachStateLocked()
	l.evalSafetyDailyLocked(now)
	l.publishBreakerLocked()
	var sources map[string]assistantwire.SpendingCapSourceUsage
	if len(l.bySource) > 0 {
		sources = make(map[string]assistantwire.SpendingCapSourceUsage, len(l.bySource))
		maps.Copy(sources, l.bySource)
	}
	return assistantwire.SpendingCapSnapshot{
		Policy:    clonePolicy(l.policy),
		Daily:     l.daily.snapshot(),
		Monthly:   l.monthly.snapshot(),
		BySource:  sources,
		UpdatedAt: l.updatedAt,
	}
}

// BeginModelCall checks the global spending cap before a model call executes
// and reserves an in-flight call slot so concurrent callers cannot overshoot
// max_calls. The caller must invoke the returned finish function (typically via
// defer); passing ran=true records the completed/attempted call and its token
// usage (priced with resolvedModel when non-empty, else model), while ran=false
// releases the reservation without counting a call.
func (l *Limiter) BeginModelCall(ctx context.Context, model, route string) (func(resolvedModel string, usage aiwire.Usage, ran bool, failed bool), error) {
	_, ctxSource := CallerFromContext(ctx)
	source := cmp.Or(ctxSource, route, "model_api")
	priority := PriorityFromContext(ctx)

	l.mu.Lock()
	now := l.now()
	l.rolloverLocked(now)
	blockErr, notices, stateChanged, notifyFn, logf := l.admitLocked(now, priority, source)
	l.publishBreakerLocked()
	if blockErr != nil {
		l.mu.Unlock()
		l.dispatchNotices(ctx, notices, notifyFn, logf)
		if len(notices) > 0 || stateChanged {
			l.maybePersist(ctx, true)
		}
		return nil, blockErr
	}
	dailyStart := l.daily.periodStart
	monthlyStart := l.monthly.periodStart
	dailyInflightGen := l.daily.inflightGen
	monthlyInflightGen := l.monthly.inflightGen
	l.daily.inflightCalls++
	l.monthly.inflightCalls++
	l.mu.Unlock()
	l.dispatchNotices(ctx, notices, notifyFn, logf)
	if len(notices) > 0 || stateChanged {
		l.maybePersist(ctx, true)
	}

	var once sync.Once
	finish := func(resolvedModel string, usage aiwire.Usage, ran bool, failed bool) {
		once.Do(func() {
			l.mu.Lock()
			now := l.now()
			l.rolloverLocked(now)
			if l.daily.periodStart.Equal(dailyStart) && l.daily.inflightGen == dailyInflightGen && l.daily.inflightCalls > 0 {
				l.daily.inflightCalls--
			}
			if l.monthly.periodStart.Equal(monthlyStart) && l.monthly.inflightGen == monthlyInflightGen && l.monthly.inflightCalls > 0 {
				l.monthly.inflightCalls--
			}
			var postNotices []assistantwire.SpendingCapNotice
			var postNotify func(context.Context, assistantwire.SpendingCapNotice)
			var postLog func(string, ...any)
			var obs UsageObserver
			var costUSD float64
			var forcePersist bool
			resolved := cmp.Or(resolvedModel, model)
			if ran {
				postNotices, postNotify, postLog, costUSD, forcePersist = l.recordModelLocked(now, resolved, source, usage)
				obs = l.usageObserver
			}
			l.publishBreakerLocked()
			l.mu.Unlock()
			l.dispatchNotices(ctx, postNotices, postNotify, postLog)
			if ran {
				l.maybePersist(ctx, forcePersist)
				if obs != nil {
					obs(ctx, resolved, source, usage, costUSD)
				}
			}
		})
	}
	return finish, nil
}

// CheckModelCall checks whether a model call may proceed under the active policy
// without reserving an in-flight slot. Prefer BeginModelCall for concurrent callers.
func (l *Limiter) CheckModelCall(ctx context.Context, model, route string) error {
	_, ctxSource := CallerFromContext(ctx)
	source := cmp.Or(ctxSource, route, "model_api")
	priority := PriorityFromContext(ctx)

	l.mu.Lock()
	now := l.now()
	l.rolloverLocked(now)
	blockErr, notices, stateChanged, notifyFn, logf := l.admitLocked(now, priority, source)
	l.publishBreakerLocked()
	l.mu.Unlock()
	l.dispatchNotices(ctx, notices, notifyFn, logf)
	if len(notices) > 0 || stateChanged {
		l.maybePersist(ctx, true)
	}
	if blockErr != nil {
		return blockErr
	}
	return nil
}

// RecordModelCall records one completed or attempted model call and its usage.
func (l *Limiter) RecordModelCall(ctx context.Context, model, route string, usage aiwire.Usage, failed bool) {
	_, ctxSource := CallerFromContext(ctx)
	source := cmp.Or(ctxSource, route, "model_api")

	l.mu.Lock()
	now := l.now()
	l.rolloverLocked(now)
	notices, notifyFn, logf, costUSD, forcePersist := l.recordModelLocked(now, model, source, usage)
	obs := l.usageObserver
	l.publishBreakerLocked()
	l.mu.Unlock()
	l.dispatchNotices(ctx, notices, notifyFn, logf)
	l.maybePersist(ctx, forcePersist)
	if obs != nil {
		obs(ctx, model, source, usage, costUSD)
	}
}

// AdmitAgentRun atomically checks the global spending cap for an Agent start or
// turn dispatch on a computer and counts the admitted run in one critical section.
func (l *Limiter) AdmitAgentRun(ctx context.Context, machine, source string) error {
	_, ctxSource := CallerFromContext(ctx)
	attr := cmp.Or(ctxSource, source, "agent_run")
	priority := PriorityFromContext(ctx)

	l.mu.Lock()
	now := l.now()
	l.rolloverLocked(now)
	blockErr, notices, stateChanged, notifyFn, logf := l.admitLocked(now, priority, attr)
	if blockErr != nil {
		l.publishBreakerLocked()
		l.mu.Unlock()
		l.dispatchNotices(ctx, notices, notifyFn, logf)
		if len(notices) > 0 || stateChanged {
			l.maybePersist(ctx, true)
		}
		return blockErr
	}
	l.daily.calls++
	l.daily.agentRuns++
	l.daily.dirtyGen++
	l.monthly.calls++
	l.monthly.agentRuns++
	l.monthly.dirtyGen++
	s := l.bySource[attr]
	s.Calls++
	l.bySource[attr] = s
	l.updatedAt = now
	postNotices, newlyBreached := l.checkPostRecordLocked(now, attr)
	notices = append(notices, postNotices...)
	if notifyFn == nil {
		notifyFn = l.onNotify
	}
	if logf == nil {
		logf = l.logf
	}
	l.publishBreakerLocked()
	l.mu.Unlock()
	l.dispatchNotices(ctx, notices, notifyFn, logf)
	l.maybePersist(ctx, newlyBreached || stateChanged || len(notices) > 0)
	return nil
}

// RecordAgentUsage records positive token deltas reported by a computer's node
// for running coding Agents, adding tokens and estimated USD cost to both daily
// and monthly windows and firing the owner notification once if a cap is crossed.
func (l *Limiter) RecordAgentUsage(ctx context.Context, machine, model, agent string, input, output, cacheRead, cacheWrite, cacheWrite1h int64) {
	inTok := max(input, 0)
	outTok := max(output, 0)
	crTok := max(cacheRead, 0)
	cwTok := max(cacheWrite, 0)
	cw1h := min(max(cacheWrite1h, 0), cwTok)
	total := inTok + outTok + crTok + cwTok
	if total == 0 {
		return
	}
	source := "agent_usage"
	if agent != "" {
		source = "agent:" + agent
	}

	l.mu.Lock()
	now := l.now()
	l.rolloverLocked(now)
	var price *proto.ModelPrice
	if l.price != nil && model != "" {
		price = l.price(model)
	}
	cost := EstimateCostUSD(price, inTok, outTok, crTok, cwTok, cw1h)
	addTokens := func(w *windowState) {
		w.inputTokens += inTok
		w.outputTokens += outTok
		w.cacheReadTokens += crTok
		w.cacheWriteTokens += cwTok
		w.totalTokens += total
		w.addCost(cost)
		w.dirtyGen++
	}
	addTokens(&l.daily)
	addTokens(&l.monthly)
	s := l.bySource[source]
	s.Tokens += total
	s.EstimatedCostUSD += cost
	l.bySource[source] = s
	l.updatedAt = now
	notices, newlyBreached := l.checkPostRecordLocked(now, source)
	notifyFn := l.onNotify
	logf := l.logf
	l.publishBreakerLocked()
	l.mu.Unlock()
	l.dispatchNotices(ctx, notices, notifyFn, logf)
	l.maybePersist(ctx, newlyBreached || len(notices) > 0)
}

func (l *Limiter) recordModelLocked(now time.Time, model, source string, usage aiwire.Usage) ([]assistantwire.SpendingCapNotice, func(context.Context, assistantwire.SpendingCapNotice), func(string, ...any), float64, bool) {
	inTok := max(int64(usage.InputTokens), 0)
	outTok := max(int64(usage.OutputTokens), 0)
	crTok := max(int64(usage.CacheReadInputTokens), 0)
	cwTok := max(int64(usage.CacheCreationInputTokens), 0)
	total := inTok + outTok + crTok + cwTok

	var price *proto.ModelPrice
	if l.price != nil && model != "" {
		price = l.price(model)
	}
	cost := EstimateCostUSD(price, inTok, outTok, crTok, cwTok, 0)

	add := func(w *windowState) {
		w.calls++
		w.modelCalls++
		w.inputTokens += inTok
		w.outputTokens += outTok
		w.cacheReadTokens += crTok
		w.cacheWriteTokens += cwTok
		w.totalTokens += total
		w.addCost(cost)
		w.dirtyGen++
	}
	add(&l.daily)
	add(&l.monthly)
	s := l.bySource[source]
	s.Calls++
	s.Tokens += total
	s.EstimatedCostUSD += cost
	l.bySource[source] = s
	l.updatedAt = now
	notices, newlyBreached := l.checkPostRecordLocked(now, source)
	return notices, l.onNotify, l.logf, cost, newlyBreached || len(notices) > 0
}

func (l *Limiter) admitLocked(now time.Time, priority, source string) (*ExceededError, []assistantwire.SpendingCapNotice, bool, func(context.Context, assistantwire.SpendingCapNotice), func(string, ...any)) {
	if !l.policy.Enabled {
		return l.admitSafetyLocked(now, priority, source), nil, false, nil, l.logf
	}
	l.clearSafetyStateLocked()
	var notices []assistantwire.SpendingCapNotice
	var firstErr *ExceededError
	var stateChanged bool

	eval := func(w *windowState, cfg assistantwire.SpendingCapWindowConfig) {
		if metric, exceeded := checkWindowExceeded(w, cfg, false); exceeded {
			prevBreached, prevMetric, prevNotified := w.breached, w.breachMetric, w.ownerNotified
			w.breached, w.breachMetric, w.breachedAt = true, cmp.Or(w.breachMetric, metric), cmp.Or(w.breachedAt, now.UTC())
			if notice, ok := l.maybeMarkNotifiedLocked(w, cfg, metric, now, source); ok {
				notices = append(notices, notice)
			}
			if w.breached != prevBreached || w.breachMetric != prevMetric || w.ownerNotified != prevNotified {
				w.dirtyGen++
				stateChanged = true
			}
			if firstErr == nil {
				firstErr = buildExceededError(w, cfg, metric, l.policy.Action, source)
			}
			return
		}
		// Tentative in-flight call reservations still reject concurrent callers so MaxCalls
		// cannot be overshot, without latching breach, owner alerts, or open breaker state
		// before completed usage actually reaches the cap.
		if metric, exceeded := checkWindowExceeded(w, cfg, true); exceeded && firstErr == nil {
			firstErr = buildExceededError(w, cfg, metric, l.policy.Action, source)
		}
	}

	eval(&l.daily, l.policy.Daily)
	eval(&l.monthly, l.policy.Monthly)

	if firstErr == nil {
		return nil, notices, stateChanged, l.onNotify, l.logf
	}
	if l.policy.Action == assistantwire.SpendingCapActionWarnOnly {
		return nil, notices, stateChanged, l.onNotify, l.logf
	}
	if l.policy.ExemptP0 && priority == assistantwire.SpendingCapPriorityP0 {
		return nil, notices, stateChanged, l.onNotify, l.logf
	}
	return firstErr, notices, stateChanged, l.onNotify, l.logf
}

func (l *Limiter) checkPostRecordLocked(now time.Time, source string) ([]assistantwire.SpendingCapNotice, bool) {
	if !l.policy.Enabled {
		return nil, l.evalSafetyDailyLocked(now)
	}
	l.clearSafetyStateLocked()
	var notices []assistantwire.SpendingCapNotice
	var newly bool
	check := func(w *windowState, cfg assistantwire.SpendingCapWindowConfig) {
		metric, exceeded := checkWindowExceeded(w, cfg, false)
		if !exceeded {
			return
		}
		newly = newly || !w.breached
		w.breached, w.breachMetric, w.breachedAt = true, cmp.Or(w.breachMetric, metric), cmp.Or(w.breachedAt, now.UTC())
		if notice, ok := l.maybeMarkNotifiedLocked(w, cfg, metric, now, source); ok {
			notices = append(notices, notice)
		}
	}
	check(&l.daily, l.policy.Daily)
	check(&l.monthly, l.policy.Monthly)
	return notices, newly
}

func (l *Limiter) refreshBreachStateLocked() {
	refresh := func(w *windowState, cfg assistantwire.SpendingCapWindowConfig) {
		if !l.policy.Enabled {
			w.breached, w.breachMetric, w.breachedAt = false, "", time.Time{}
			return
		}
		metric, exceeded := checkWindowExceeded(w, cfg, false)
		w.breached, w.breachMetric = exceeded, metric
		if exceeded {
			w.breachedAt = cmp.Or(w.breachedAt, l.now().UTC())
		} else {
			w.breachedAt = time.Time{}
		}
	}
	refresh(&l.daily, l.policy.Daily)
	refresh(&l.monthly, l.policy.Monthly)
}

func (w *windowState) addCost(delta float64) {
	if delta <= 0 || math.IsNaN(delta) || math.IsInf(delta, 0) {
		return
	}
	t := w.estimatedCostUSD + delta
	if math.Abs(w.estimatedCostUSD) >= math.Abs(delta) {
		w.costComp += (w.estimatedCostUSD - t) + delta
	} else {
		w.costComp += (delta - t) + w.estimatedCostUSD
	}
	w.estimatedCostUSD = t
}

func (w windowState) costUSD() float64 {
	return w.estimatedCostUSD + w.costComp
}

func costLimitReached(used, limit float64) bool {
	return used > 0 && limit > 0 && used >= limit*(1-1e-15)
}

func checkWindowExceeded(w *windowState, cfg assistantwire.SpendingCapWindowConfig, includeInflight bool) (string, bool) {
	if cfg.MaxCostUSD != nil && *cfg.MaxCostUSD > 0 && costLimitReached(w.costUSD(), *cfg.MaxCostUSD) {
		return assistantwire.SpendingCapMetricCostUSD, true
	}
	if cfg.MaxTokens != nil && *cfg.MaxTokens > 0 && w.totalTokens >= *cfg.MaxTokens {
		return assistantwire.SpendingCapMetricTokens, true
	}
	calls := w.calls
	if includeInflight {
		calls += w.inflightCalls
	}
	if cfg.MaxCalls != nil && *cfg.MaxCalls > 0 && calls >= *cfg.MaxCalls {
		return assistantwire.SpendingCapMetricCalls, true
	}
	return "", false
}

func (l *Limiter) maybeMarkNotifiedLocked(w *windowState, cfg assistantwire.SpendingCapWindowConfig, metric string, now time.Time, source string) (assistantwire.SpendingCapNotice, bool) {
	if w.ownerNotified {
		return assistantwire.SpendingCapNotice{}, false
	}
	ts := now.UTC()
	w.ownerNotified = true
	w.ownerNotifiedAt = &ts
	notice := buildNotice(w, cfg, metric, l.policy.Action, source)
	return notice, true
}

func buildExceededError(w *windowState, cfg assistantwire.SpendingCapWindowConfig, metric, action, source string) *ExceededError {
	e := &ExceededError{
		window:      w.name,
		metric:      metric,
		action:      cmp.Or(action, assistantwire.SpendingCapActionStop),
		resetsAt:    w.resetsAt,
		usedCostUSD: w.costUSD(),
		usedTokens:  w.totalTokens,
		usedCalls:   w.calls,
		source:      source,
	}
	if cfg.MaxCostUSD != nil {
		e.limitCostUSD = *cfg.MaxCostUSD
	}
	if cfg.MaxTokens != nil {
		e.limitTokens = *cfg.MaxTokens
	}
	if cfg.MaxCalls != nil {
		e.limitCalls = *cfg.MaxCalls
	}
	return e
}

func buildNotice(w *windowState, cfg assistantwire.SpendingCapWindowConfig, metric, action, source string) assistantwire.SpendingCapNotice {
	n := assistantwire.SpendingCapNotice{
		Window:      w.name,
		PeriodStart: w.periodStart,
		ResetsAt:    w.resetsAt,
		Metric:      metric,
		Action:      cmp.Or(action, assistantwire.SpendingCapActionStop),
		UsedCostUSD: w.costUSD(),
		UsedTokens:  w.totalTokens,
		UsedCalls:   w.calls,
		Source:      source,
	}
	if cfg.MaxCostUSD != nil {
		n.LimitCostUSD = *cfg.MaxCostUSD
	}
	if cfg.MaxTokens != nil {
		n.LimitTokens = *cfg.MaxTokens
	}
	if cfg.MaxCalls != nil {
		n.LimitCalls = *cfg.MaxCalls
	}
	detail := formatBreachDetail(metric, n.UsedCostUSD, n.LimitCostUSD, n.UsedTokens, n.LimitTokens, n.UsedCalls, n.LimitCalls)
	n.Summary = fmt.Sprintf("%s %s spending cap reached (%s); action=%s; resets_at=%s",
		n.Window, n.Metric, detail, n.Action, n.ResetsAt.UTC().Format(time.RFC3339))
	return n
}

func (l *Limiter) dispatchNotices(ctx context.Context, notices []assistantwire.SpendingCapNotice, notifyFn func(context.Context, assistantwire.SpendingCapNotice), logf func(string, ...any)) {
	for _, n := range notices {
		if logf != nil {
			logf("spendcap: %s source=%q", n.Summary, n.Source)
		}
		if notifyFn != nil {
			notifyFn(ctx, n)
		}
	}
}

func (l *Limiter) now() time.Time {
	if l.clock != nil {
		return l.clock()
	}
	return time.Now()
}

func (l *Limiter) loc() *time.Location {
	if l.location != nil {
		if loc := l.location(); loc != nil {
			return loc
		}
	}
	return time.UTC
}

func (l *Limiter) rolloverLocked(now time.Time) {
	loc := l.loc()
	dStart, dEnd := dailyBounds(now, loc)
	if l.daily.periodStart.IsZero() || !now.Before(l.daily.resetsAt) || !l.daily.periodStart.Equal(dStart) {
		l.resetWindowLocked(&l.daily, dStart, dEnd)
		l.clearSafetyStateLocked()
		clear(l.bySource)
	}
	mStart, mEnd := monthlyBounds(now, loc)
	if l.monthly.periodStart.IsZero() || !now.Before(l.monthly.resetsAt) || !l.monthly.periodStart.Equal(mStart) {
		l.resetWindowLocked(&l.monthly, mStart, mEnd)
	}
}

func (l *Limiter) resetWindowLocked(w *windowState, start, end time.Time) {
	name, resetGen, dirtyGen, inflightGen := w.name, w.resetGen, w.dirtyGen, w.inflightGen+1
	*w = windowState{
		name:         name,
		periodStart:  start,
		resetsAt:     end,
		resetGen:     resetGen,
		dirtyGen:     dirtyGen,
		persistedGen: dirtyGen,
		inflightGen:  inflightGen,
	}
}

// localDateStart returns the earliest valid instant on or after the local calendar
// date (year, month, day) in loc. When midnight falls inside a spring-forward DST
// gap (or on a skipped date-line calendar day), Go's time.Date resolves to an instant
// on the prior local day; advancing to ZoneBounds()'s transition end lands on the
// exact first instant of the day (for example 01:00 on a midnight spring-forward).
// When midnight repeats on a fall-back transition on the same calendar date
// (for example East-of-UTC 01:00 -> 00:00), time.Date resolves to the later pass;
// ZoneBounds() lets us step back to the first midnight pass on that date.
func localDateStart(year int, month time.Month, day int, loc *time.Location) time.Time {
	y, m, d := time.Date(year, month, day, 0, 0, 0, 0, time.UTC).Date()
	t := time.Date(y, m, d, 0, 0, 0, 0, loc)
	ty, tm, td := t.Date()
	if ty != y || tm != m || td != d {
		target := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		got := time.Date(ty, tm, td, 0, 0, 0, 0, time.UTC)
		start, end := t.ZoneBounds()
		if got.Before(target) && !end.IsZero() {
			return end.In(loc)
		}
		if got.After(target) && !start.IsZero() {
			sy, sm, sd := start.In(loc).Date()
			if !time.Date(sy, sm, sd, 0, 0, 0, 0, time.UTC).Before(target) {
				return start.In(loc)
			}
		}
		return t
	}
	if start, _ := t.ZoneBounds(); !start.IsZero() {
		sy, sm, sd := start.In(loc).Date()
		if sy == y && sm == m && sd == d {
			prev := start.Add(-time.Nanosecond).In(loc)
			if py, pm, pd := prev.Date(); py == y && pm == m && pd == d {
				_, prevOff := prev.Zone()
				_, curOff := t.Zone()
				if earlier := t.Add(time.Duration(curOff-prevOff) * time.Second); earlier.Year() == y && earlier.Month() == m && earlier.Day() == d {
					return earlier
				}
			}
		}
	}
	return t
}

func dailyBounds(now time.Time, loc *time.Location) (time.Time, time.Time) {
	y, m, d := now.In(loc).Date()
	return localDateStart(y, m, d, loc), localDateStart(y, m, d+1, loc)
}

func monthlyBounds(now time.Time, loc *time.Location) (time.Time, time.Time) {
	y, m, _ := now.In(loc).Date()
	return localDateStart(y, m, 1, loc), localDateStart(y, m+1, 1, loc)
}

func (w windowState) snapshot() assistantwire.SpendingCapWindowUsage {
	out := assistantwire.SpendingCapWindowUsage{
		Window:           w.name,
		PeriodStart:      w.periodStart,
		ResetsAt:         w.resetsAt,
		Calls:            w.calls,
		ModelCalls:       w.modelCalls,
		AgentRuns:        w.agentRuns,
		InputTokens:      w.inputTokens,
		OutputTokens:     w.outputTokens,
		CacheReadTokens:  w.cacheReadTokens,
		CacheWriteTokens: w.cacheWriteTokens,
		TotalTokens:      w.totalTokens,
		EstimatedCostUSD: w.costUSD(),
		Breached:         w.breached,
		BreachMetric:     w.breachMetric,
		OwnerNotified:    w.ownerNotified,
	}
	if w.ownerNotifiedAt != nil {
		ts := *w.ownerNotifiedAt
		out.OwnerNotifiedAt = &ts
	}
	return out
}

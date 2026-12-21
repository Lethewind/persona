package pace

import (
	"cmp"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
)

const (
	defaultCooldownTriggerCount   = 2
	defaultLongRetryAfterSeconds  = 30
	defaultPacingIntervalMs       = 2000
	defaultCooldownInitialSeconds = 15
	defaultCooldownMaxSeconds     = 300
	defaultBurstWindowSeconds     = 60
	defaultProbeTimeoutSeconds    = 90
	defaultRampUpSuccesses        = 2
	defaultFailoverCooldownTrips  = 2

	entryRetainWindow = 15 * time.Minute
	maxTrackedEntries = 512
	maxSeenTurns      = 128
)

type resolvedPolicy struct {
	enabled               bool
	dispatchPacing        bool
	cooldownTrigger       int
	longRetryAfter        time.Duration
	pacingInterval        time.Duration
	cooldownInitial       time.Duration
	cooldownMax           time.Duration
	burstWindow           time.Duration
	probeTimeout          time.Duration
	rampUpSuccesses       int
	failoverCooldownTrips int
}

// PolicyEnabled reports whether shared channel 429 coordination is active for policy.
func PolicyEnabled(policy *assistantwire.ChannelPacePolicy) bool {
	return policy == nil || policy.Mode != assistantwire.ChannelPaceModeDisabled
}

// DispatchPacingEnabled reports whether opt-in per-channel pacing applies to non-429 concurrent dispatches.
func DispatchPacingEnabled(policy *assistantwire.ChannelPacePolicy) bool {
	return policy != nil && policy.DispatchPacing
}

func resolvePolicy(policy *assistantwire.ChannelPacePolicy) resolvedPolicy {
	out := resolvedPolicy{
		enabled:               PolicyEnabled(policy),
		dispatchPacing:        DispatchPacingEnabled(policy),
		cooldownTrigger:       defaultCooldownTriggerCount,
		longRetryAfter:        defaultLongRetryAfterSeconds * time.Second,
		pacingInterval:        defaultPacingIntervalMs * time.Millisecond,
		cooldownInitial:       defaultCooldownInitialSeconds * time.Second,
		cooldownMax:           defaultCooldownMaxSeconds * time.Second,
		burstWindow:           defaultBurstWindowSeconds * time.Second,
		probeTimeout:          defaultProbeTimeoutSeconds * time.Second,
		rampUpSuccesses:       defaultRampUpSuccesses,
		failoverCooldownTrips: defaultFailoverCooldownTrips,
	}
	if policy == nil {
		return out
	}
	if policy.CooldownTriggerCount > 0 {
		out.cooldownTrigger = policy.CooldownTriggerCount
	}
	if policy.LongRetryAfterSeconds > 0 {
		out.longRetryAfter = time.Duration(policy.LongRetryAfterSeconds) * time.Second
	}
	if policy.PacingIntervalMs > 0 {
		out.pacingInterval = time.Duration(policy.PacingIntervalMs) * time.Millisecond
	}
	if policy.CooldownInitialSeconds > 0 {
		out.cooldownInitial = time.Duration(policy.CooldownInitialSeconds) * time.Second
	}
	if policy.CooldownMaxSeconds > 0 {
		out.cooldownMax = time.Duration(policy.CooldownMaxSeconds) * time.Second
	}
	if out.cooldownMax < out.cooldownInitial {
		out.cooldownMax = out.cooldownInitial
	}
	if policy.BurstWindowSeconds > 0 {
		out.burstWindow = time.Duration(policy.BurstWindowSeconds) * time.Second
	}
	if policy.ProbeTimeoutSeconds > 0 {
		out.probeTimeout = time.Duration(policy.ProbeTimeoutSeconds) * time.Second
	}
	if policy.RampUpSuccesses > 0 {
		out.rampUpSuccesses = policy.RampUpSuccesses
	}
	if policy.FailoverCooldownTrips > 0 {
		out.failoverCooldownTrips = policy.FailoverCooldownTrips
	}
	return out
}

type channelEntry struct {
	key            assistantwire.ChannelPaceKey
	state          assistantwire.ChannelPaceState
	consecutive429 int
	cooldownLevel  int
	coolingUntil   time.Time
	nextPaceAt     time.Time
	nextDeferAt    time.Time
	probeInFlight  bool
	probeStartedAt time.Time
	probeSeq       uint64
	rampRemaining  int
	last429At      time.Time
	last429TurnAt  time.Time
	lastSuccessAt  time.Time
	clearedAt      time.Time
	lastActivityAt time.Time
	seenTurns      map[string]time.Time
	deferredCount  int64
	probeCount     int64
	cooldownTrips  int64
}

func (e *channelEntry) setNextPace(at time.Time) {
	e.nextPaceAt = at
	e.nextDeferAt = time.Time{}
}

func (e *channelEntry) deferRetryAt(interval time.Duration, rng func(int64) int64) time.Time {
	retryAt := e.nextPaceAt
	if e.nextDeferAt.After(retryAt) {
		retryAt = e.nextDeferAt
	}
	e.nextDeferAt = retryAt.Add(jitterPositive(interval, rng))
	return retryAt
}

func (e *channelEntry) status() assistantwire.ChannelPaceStatus {
	return assistantwire.ChannelPaceStatus{
		Key:            e.key,
		State:          e.state,
		Consecutive429: e.consecutive429,
		CooldownLevel:  e.cooldownLevel,
		CoolingUntil:   e.coolingUntil,
		NextPaceAt:     e.nextPaceAt,
		ProbeInFlight:  e.probeInFlight,
		ProbeStartedAt: e.probeStartedAt,
		RampRemaining:  e.rampRemaining,
		Last429At:      e.last429At,
		LastSuccessAt:  e.lastSuccessAt,
		DeferredCount:  e.deferredCount,
		ProbeCount:     e.probeCount,
		CooldownTrips:  e.cooldownTrips,
	}
}

// Coordinator holds in-memory shared HTTP 429 pacing, cooldown, and half-open probe state
// across concurrent workers sharing upstream channels/pools. Its zero value is ready for use.
type Coordinator struct {
	mu      sync.Mutex
	entries map[assistantwire.ChannelPaceKey]*channelEntry
	nowFn   func() time.Time
	int64n  func(int64) int64
}

// New returns a ready Coordinator. Optional clock and rng overrides default to time.Now and rand.Int64N.
func New(nowFn func() time.Time, int64n func(int64) int64) *Coordinator {
	return &Coordinator{nowFn: nowFn, int64n: int64n}
}

// SetClock replaces the clock source used when callers omit an explicit timestamp.
func (c *Coordinator) SetClock(nowFn func() time.Time) {
	c.mu.Lock()
	c.nowFn = nowFn
	c.mu.Unlock()
}

// SetRand replaces the random source used for bounded positive jitter.
func (c *Coordinator) SetRand(int64n func(int64) int64) {
	c.mu.Lock()
	c.int64n = int64n
	c.mu.Unlock()
}

func (c *Coordinator) resolveTime(at time.Time) time.Time {
	if !at.IsZero() {
		return at.UTC()
	}
	if c.nowFn != nil {
		return c.nowFn().UTC()
	}
	return time.Now().UTC()
}

func (c *Coordinator) rngLocked() func(int64) int64 {
	if c.int64n != nil {
		return c.int64n
	}
	return rand.Int64N
}

// jitterPositive adds bounded positive jitter in [0, base/4] using rng.
func jitterPositive(base time.Duration, rng func(int64) int64) time.Duration {
	if base <= 0 {
		return 0
	}
	spread := base / 4
	if spread <= 0 {
		return base
	}
	return base + time.Duration(rng(int64(spread)+1))
}

func normalizeKey(key assistantwire.ChannelPaceKey) (assistantwire.ChannelPaceKey, bool) {
	ch := strings.ToLower(strings.TrimSpace(key.Channel))
	if ch == "" {
		return assistantwire.ChannelPaceKey{}, false
	}
	return assistantwire.ChannelPaceKey{
		Channel: ch,
		Model:   strings.ToLower(strings.TrimSpace(key.Model)),
	}, true
}

func (c *Coordinator) entryLocked(key assistantwire.ChannelPaceKey, now time.Time) *channelEntry {
	if c.entries == nil {
		c.entries = map[assistantwire.ChannelPaceKey]*channelEntry{}
	}
	if e, ok := c.entries[key]; ok {
		return e
	}
	c.pruneLocked(now)
	e := &channelEntry{
		key:            key,
		state:          assistantwire.ChannelPaceNormal,
		lastActivityAt: now,
	}
	c.entries[key] = e
	return e
}

func (c *Coordinator) pruneLocked(now time.Time) {
	if len(c.entries) == 0 {
		return
	}
	maps.DeleteFunc(c.entries, func(_ assistantwire.ChannelPaceKey, e *channelEntry) bool {
		if e.state == assistantwire.ChannelPaceCooling && e.coolingUntil.After(now) {
			return false
		}
		if e.state == assistantwire.ChannelPaceHalfOpen && e.probeInFlight {
			return false
		}
		return now.Sub(e.lastActivityAt) > entryRetainWindow
	})
	for len(c.entries) >= maxTrackedEntries {
		var oldestKey assistantwire.ChannelPaceKey
		var oldestAt time.Time
		found := false
		for k, e := range c.entries {
			if !found || e.lastActivityAt.Before(oldestAt) {
				oldestKey, oldestAt, found = k, e.lastActivityAt, true
			}
		}
		if !found {
			break
		}
		delete(c.entries, oldestKey)
	}
}

// RecordRateLimit records a transient HTTP 429 observation on key.
//
// Repeated observations of the same (sessionID, turnAt) are deduplicated so multiple polling
// paths do not artificially escalate an isolated transient 429 into a shared cooldown.
//
// Tier 1 (isolated transient 429 with retryAfter < LongRetryAfter): enters pacing without
// tripping shared cooldown.
// Tier 2 (consecutive 429s >= CooldownTriggerCount, retryAfter >= LongRetryAfter, or a failed
// half-open probe): arms or escalates shared channel cooldown with bounded jittered backoff.
func (c *Coordinator) RecordRateLimit(
	key assistantwire.ChannelPaceKey,
	sessionID string,
	turnAt time.Time,
	retryAfter time.Duration,
	policy *assistantwire.ChannelPacePolicy,
	at time.Time,
) assistantwire.ChannelPaceStatus {
	norm, ok := normalizeKey(key)
	if !ok {
		return assistantwire.ChannelPaceStatus{State: assistantwire.ChannelPaceNormal}
	}
	cfg := resolvePolicy(policy)
	if !cfg.enabled {
		return assistantwire.ChannelPaceStatus{Key: norm, State: assistantwire.ChannelPaceNormal}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.resolveTime(at)
	turnUTC := turnAt.UTC()
	e := c.entryLocked(norm, now)
	e.lastActivityAt = now

	// Ignore stale observations from turns that finished at or before a clean recovery.
	if !turnUTC.IsZero() && !e.clearedAt.IsZero() && !turnUTC.After(e.clearedAt) {
		return e.status()
	}
	// Deduplicate repeated reads of the same failed session turn.
	sessionID = strings.TrimSpace(sessionID)
	if sessionID != "" && !turnUTC.IsZero() {
		if seenAt, seen := e.seenTurns[sessionID]; seen && !turnUTC.After(seenAt) {
			return e.status()
		}
	}
	if e.seenTurns != nil {
		maps.DeleteFunc(e.seenTurns, func(_ string, ts time.Time) bool {
			return now.Sub(ts) > entryRetainWindow
		})
	}
	if sessionID != "" && !turnUTC.IsZero() {
		if e.seenTurns == nil {
			e.seenTurns = map[string]time.Time{}
		}
		if len(e.seenTurns) >= maxSeenTurns {
			clear(e.seenTurns)
		}
		e.seenTurns[sessionID] = turnUTC
	}
	if !turnUTC.IsZero() && turnUTC.After(e.last429TurnAt) {
		e.last429TurnAt = turnUTC
	}

	rng := c.rngLocked()
	withinBurst := !e.last429At.IsZero() && now.Sub(e.last429At) <= cfg.burstWindow
	if withinBurst || e.state == assistantwire.ChannelPaceCooling || e.state == assistantwire.ChannelPaceHalfOpen {
		e.consecutive429++
	} else {
		e.consecutive429 = 1
	}
	e.last429At = now

	shouldCool := e.state == assistantwire.ChannelPaceHalfOpen ||
		e.state == assistantwire.ChannelPaceCooling ||
		e.consecutive429 >= cfg.cooldownTrigger ||
		(retryAfter > 0 && retryAfter >= cfg.longRetryAfter)

	if !shouldCool {
		// Tier 1: isolated transient 429 stays on primary with gentle per-channel pacing.
		e.state = assistantwire.ChannelPacePacing
		e.rampRemaining = 0
		paced := now.Add(jitterPositive(cfg.pacingInterval, rng))
		if paced.After(e.nextPaceAt) {
			e.setNextPace(paced)
		}
		return e.status()
	}

	// Tier 2: arm or escalate shared channel cooldown.
	wasCoolingActive := e.state == assistantwire.ChannelPaceCooling && e.coolingUntil.After(now)
	if e.state == assistantwire.ChannelPaceHalfOpen {
		e.probeInFlight = false
		e.probeStartedAt = time.Time{}
		e.cooldownLevel++
		e.cooldownTrips++
	} else if !wasCoolingActive {
		if !withinBurst && e.cooldownLevel > 0 {
			e.cooldownLevel = 0
		}
		e.cooldownLevel++
		e.cooldownTrips++
	}

	attempt := max(e.cooldownLevel-1, 0)
	floor := min(cfg.cooldownInitial, cfg.cooldownMax)
	for i := 0; i < attempt && floor < cfg.cooldownMax; i++ {
		floor = min(floor, cfg.cooldownMax/2) * 2
	}
	floor = min(floor, cfg.cooldownMax)
	clampedHint := retryAfter
	if clampedHint > cfg.cooldownMax {
		clampedHint = cfg.cooldownMax
	}
	delay := modelretry.DelayWithHintRand(floor, floor, cfg.cooldownMax, 0, clampedHint, true, rng)
	until := now.Add(delay).UTC()
	if until.After(e.coolingUntil) {
		e.coolingUntil = until
	}
	e.state = assistantwire.ChannelPaceCooling
	e.probeInFlight = false
	e.probeStartedAt = time.Time{}
	e.rampRemaining = 0
	e.nextDeferAt = time.Time{}
	return e.status()
}

// RecordSuccess records a clean completed turn on key, closing a half-open probe into
// gradual paced ramp-up and eventually returning the channel to normal state.
func (c *Coordinator) RecordSuccess(
	key assistantwire.ChannelPaceKey,
	turnAt time.Time,
	policy *assistantwire.ChannelPacePolicy,
	at time.Time,
) assistantwire.ChannelPaceStatus {
	norm, ok := normalizeKey(key)
	if !ok {
		return assistantwire.ChannelPaceStatus{State: assistantwire.ChannelPaceNormal}
	}
	cfg := resolvePolicy(policy)
	if !cfg.enabled {
		return assistantwire.ChannelPaceStatus{Key: norm, State: assistantwire.ChannelPaceNormal}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, exists := c.entries[norm]
	if !exists {
		return assistantwire.ChannelPaceStatus{Key: norm, State: assistantwire.ChannelPaceNormal}
	}
	now := c.resolveTime(at)
	turnUTC := turnAt.UTC()
	if !turnUTC.IsZero() && !e.last429TurnAt.IsZero() && turnUTC.Before(e.last429TurnAt) {
		return e.status()
	}
	e.lastActivityAt = now
	e.lastSuccessAt = now
	if !turnUTC.IsZero() && turnUTC.After(e.clearedAt) {
		e.clearedAt = turnUTC
		if e.seenTurns != nil {
			maps.DeleteFunc(e.seenTurns, func(_ string, ts time.Time) bool {
				return !ts.After(e.clearedAt)
			})
		}
	}
	e.consecutive429 = 0

	switch e.state {
	case assistantwire.ChannelPaceHalfOpen, assistantwire.ChannelPaceCooling:
		e.probeInFlight = false
		e.probeStartedAt = time.Time{}
		e.coolingUntil = time.Time{}
		if cfg.rampUpSuccesses > 0 {
			e.state = assistantwire.ChannelPacePacing
			e.rampRemaining = cfg.rampUpSuccesses
			e.setNextPace(now)
		} else {
			e.state = assistantwire.ChannelPaceNormal
			e.cooldownLevel = 0
			e.rampRemaining = 0
			e.setNextPace(time.Time{})
		}
	case assistantwire.ChannelPacePacing:
		if e.rampRemaining > 0 {
			e.rampRemaining--
			if e.rampRemaining == 0 {
				e.state = assistantwire.ChannelPaceNormal
				e.cooldownLevel = 0
				e.setNextPace(time.Time{})
			}
		} else {
			e.state = assistantwire.ChannelPaceNormal
			e.cooldownLevel = 0
			e.setNextPace(time.Time{})
		}
	}
	return e.status()
}

// Acquire checks whether one pending wake or concurrent dispatch on key may proceed at now.
//
//   - normal: admitted immediately (or gently paced when opt-in DispatchPacing is enabled).
//   - pacing / ramp-up: admits one worker per pacing slot and staggers peers across subsequent slots.
//   - cooling: defers all peers until coolingUntil (+ jitter); once expired, transitions to half-open
//     and admits exactly one single probe carrying ProbeToken.
//   - half-open: defers peers while the probe is in flight (until ProbeTimeout elapses).
func (c *Coordinator) Acquire(
	key assistantwire.ChannelPaceKey,
	policy *assistantwire.ChannelPacePolicy,
	at time.Time,
) assistantwire.ChannelPaceDecision {
	norm, ok := normalizeKey(key)
	if !ok {
		return assistantwire.ChannelPaceDecision{
			Action: assistantwire.ChannelPaceAdmit,
			State:  assistantwire.ChannelPaceNormal,
			Reason: assistantwire.ChannelPaceReasonOK,
		}
	}
	cfg := resolvePolicy(policy)
	if !cfg.enabled {
		return assistantwire.ChannelPaceDecision{
			Action: assistantwire.ChannelPaceAdmit,
			State:  assistantwire.ChannelPaceNormal,
			Reason: assistantwire.ChannelPaceReasonDisabled,
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.resolveTime(at)
	rng := c.rngLocked()
	e, exists := c.entries[norm]
	if !exists {
		if !cfg.dispatchPacing || cfg.pacingInterval <= 0 {
			return assistantwire.ChannelPaceDecision{
				Action: assistantwire.ChannelPaceAdmit,
				State:  assistantwire.ChannelPaceNormal,
				Reason: assistantwire.ChannelPaceReasonOK,
			}
		}
		e = c.entryLocked(norm, now)
	}
	e.lastActivityAt = now

	switch e.state {
	case assistantwire.ChannelPaceCooling:
		if now.Before(e.coolingUntil) {
			e.deferredCount++
			retryAt := e.coolingUntil
			if cfg.pacingInterval > 0 {
				retryAt = retryAt.Add(jitterPositive(cfg.pacingInterval, rng) - cfg.pacingInterval)
			}
			return assistantwire.ChannelPaceDecision{
				Action:  assistantwire.ChannelPaceDefer,
				State:   assistantwire.ChannelPaceCooling,
				Reason:  assistantwire.ChannelPaceReasonCooling,
				RetryAt: retryAt.UTC(),
			}
		}
		// Cooldown expired: admit exactly one half-open recovery probe.
		e.state = assistantwire.ChannelPaceHalfOpen
		e.probeInFlight = true
		e.probeStartedAt = now
		e.probeSeq++
		e.probeCount++
		e.setNextPace(now)
		return assistantwire.ChannelPaceDecision{
			Action:     assistantwire.ChannelPaceProbe,
			State:      assistantwire.ChannelPaceHalfOpen,
			Reason:     assistantwire.ChannelPaceReasonHalfOpenProbe,
			ProbeToken: e.probeSeq,
		}

	case assistantwire.ChannelPaceHalfOpen:
		if !e.probeInFlight || (!e.probeStartedAt.IsZero() && now.Sub(e.probeStartedAt) >= cfg.probeTimeout) {
			e.probeInFlight = true
			e.probeStartedAt = now
			e.probeSeq++
			e.probeCount++
			e.setNextPace(now)
			return assistantwire.ChannelPaceDecision{
				Action:     assistantwire.ChannelPaceProbe,
				State:      assistantwire.ChannelPaceHalfOpen,
				Reason:     assistantwire.ChannelPaceReasonHalfOpenProbe,
				ProbeToken: e.probeSeq,
			}
		}
		e.deferredCount++
		base := now
		if e.nextPaceAt.After(base) {
			base = e.nextPaceAt
		}
		retryAt := base.Add(jitterPositive(cfg.pacingInterval, rng))
		if capAt := e.probeStartedAt.Add(cfg.probeTimeout); !e.probeStartedAt.IsZero() && retryAt.After(capAt) {
			retryAt = capAt
		}
		e.nextPaceAt = retryAt
		return assistantwire.ChannelPaceDecision{
			Action:  assistantwire.ChannelPaceDefer,
			State:   assistantwire.ChannelPaceHalfOpen,
			Reason:  assistantwire.ChannelPaceReasonHalfOpenBusy,
			RetryAt: retryAt.UTC(),
		}

	case assistantwire.ChannelPacePacing:
		if e.rampRemaining == 0 && !e.last429At.IsZero() && now.Sub(e.last429At) > cfg.burstWindow {
			e.state = assistantwire.ChannelPaceNormal
			e.consecutive429 = 0
			e.cooldownLevel = 0
			e.setNextPace(time.Time{})
			return assistantwire.ChannelPaceDecision{
				Action: assistantwire.ChannelPaceAdmit,
				State:  assistantwire.ChannelPaceNormal,
				Reason: assistantwire.ChannelPaceReasonOK,
			}
		}
		reason := assistantwire.ChannelPaceReasonPacing
		if e.rampRemaining > 0 {
			reason = assistantwire.ChannelPaceReasonRampUp
		}
		if e.nextPaceAt.IsZero() || !now.Before(e.nextPaceAt) {
			e.setNextPace(now.Add(jitterPositive(cfg.pacingInterval, rng)))
			return assistantwire.ChannelPaceDecision{
				Action: assistantwire.ChannelPaceAdmit,
				State:  assistantwire.ChannelPacePacing,
				Reason: reason,
			}
		}
		e.deferredCount++
		retryAt := e.deferRetryAt(cfg.pacingInterval, rng)
		return assistantwire.ChannelPaceDecision{
			Action:  assistantwire.ChannelPaceDefer,
			State:   assistantwire.ChannelPacePacing,
			Reason:  reason,
			RetryAt: retryAt.UTC(),
		}

	default:
		if cfg.dispatchPacing && cfg.pacingInterval > 0 {
			if !e.nextPaceAt.IsZero() && now.Before(e.nextPaceAt) {
				e.deferredCount++
				retryAt := e.deferRetryAt(cfg.pacingInterval, rng)
				return assistantwire.ChannelPaceDecision{
					Action:  assistantwire.ChannelPaceDefer,
					State:   assistantwire.ChannelPaceNormal,
					Reason:  assistantwire.ChannelPaceReasonPacing,
					RetryAt: retryAt.UTC(),
				}
			}
			e.setNextPace(now.Add(jitterPositive(cfg.pacingInterval, rng)))
		}
		return assistantwire.ChannelPaceDecision{
			Action: assistantwire.ChannelPaceAdmit,
			State:  assistantwire.ChannelPaceNormal,
			Reason: assistantwire.ChannelPaceReasonOK,
		}
	}
}

// ReleaseProbe releases an in-flight half-open probe whose local delivery failed before
// reaching the upstream, allowing another waiting worker to probe without waiting for ProbeTimeout.
func (c *Coordinator) ReleaseProbe(key assistantwire.ChannelPaceKey, token uint64) {
	norm, ok := normalizeKey(key)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, exists := c.entries[norm]
	if !exists || !e.probeInFlight || (token != 0 && e.probeSeq != token) {
		return
	}
	e.probeInFlight = false
	e.probeStartedAt = time.Time{}
}

// CooldownUntil reports whether key currently has an active shared cooldown at now, returning
// the earliest jitter-safe retry time >= coolingUntil when active.
func (c *Coordinator) CooldownUntil(
	key assistantwire.ChannelPaceKey,
	policy *assistantwire.ChannelPacePolicy,
	at time.Time,
) (time.Time, bool) {
	norm, ok := normalizeKey(key)
	if !ok || !PolicyEnabled(policy) {
		return time.Time{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, exists := c.entries[norm]
	if !exists || e.state != assistantwire.ChannelPaceCooling {
		return time.Time{}, false
	}
	now := c.resolveTime(at)
	if !e.coolingUntil.After(now) {
		return time.Time{}, false
	}
	return e.coolingUntil, true
}

// AllowFailover enforces the Tier 3 no-premature-failover invariant: candidate failover or
// model downgrade may engage only after confirmed hard quota exhaustion, exhausted worker
// retry budgets, or repeated sustained shared cooldown trips on the primary channel.
func (c *Coordinator) AllowFailover(
	key assistantwire.ChannelPaceKey,
	workerRetriesExhausted bool,
	hardQuotaExhausted bool,
	policy *assistantwire.ChannelPacePolicy,
	at time.Time,
) bool {
	if hardQuotaExhausted || workerRetriesExhausted {
		return true
	}
	norm, ok := normalizeKey(key)
	if !ok {
		return false
	}
	cfg := resolvePolicy(policy)
	if !cfg.enabled {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, exists := c.entries[norm]
	if !exists {
		return false
	}
	now := c.resolveTime(at)
	return e.state == assistantwire.ChannelPaceCooling &&
		e.coolingUntil.After(now) &&
		e.cooldownLevel >= cfg.failoverCooldownTrips
}

// Status returns the current observable status for key at now.
func (c *Coordinator) Status(key assistantwire.ChannelPaceKey, at time.Time) assistantwire.ChannelPaceStatus {
	norm, ok := normalizeKey(key)
	if !ok {
		return assistantwire.ChannelPaceStatus{State: assistantwire.ChannelPaceNormal}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, exists := c.entries[norm]
	if !exists {
		return assistantwire.ChannelPaceStatus{Key: norm, State: assistantwire.ChannelPaceNormal}
	}
	_ = c.resolveTime(at)
	return e.status()
}

// Snapshot returns all tracked channel statuses sorted deterministically by (channel, model).
func (c *Coordinator) Snapshot(at time.Time) []assistantwire.ChannelPaceStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.resolveTime(at)
	c.pruneLocked(now)
	out := make([]assistantwire.ChannelPaceStatus, 0, len(c.entries))
	for _, e := range c.entries {
		out = append(out, e.status())
	}
	slices.SortFunc(out, func(a, b assistantwire.ChannelPaceStatus) int {
		return cmp.Or(cmp.Compare(a.Key.Channel, b.Key.Channel), cmp.Compare(a.Key.Model, b.Key.Model))
	})
	return out
}

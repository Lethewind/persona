// Package liveness provides pure-stdlib supervision primitives shared across
// managed extension processes and runtime socket connections: consecutive strike
// counting, sliding-window OOM/crash restart tracking with exponential backoff,
// and a sleep-gap-immune observe/enforce liveness state machine.
//
//persona:layer library
package liveness

import (
	"strings"
	"sync"
	"time"
)

const (
	DefaultThreshold         = 3
	DefaultRecoverSuccesses  = 2
	DefaultExpectedMax       = 20 * time.Second
	DefaultSleepGapThreshold = 10 * time.Second
	DefaultWakeGrace         = 30 * time.Second
)

// State is the closed liveness state of a supervised target.
type State struct{ name string }

var (
	StateHealthy     = State{"healthy"}
	StateSuspect     = State{"suspect"}
	StateQuarantined = State{"quarantined"}
	StateRecovering  = State{"recovering"}
)

func (s State) String() string {
	if s.name == "" {
		return StateHealthy.name
	}
	return s.name
}

// Mode controls whether the monitor only observes stalls or enforces quarantine.
type Mode struct{ name string }

var (
	ModeObserve = Mode{"observe"}
	ModeEnforce = Mode{"enforce"}
)

func (m Mode) String() string {
	if m.name == "" {
		return ModeObserve.name
	}
	return m.name
}

// ParseMode parses a supervision mode; only explicit "enforce" enables enforcement.
func ParseMode(raw string) Mode {
	if strings.EqualFold(strings.TrimSpace(raw), ModeEnforce.name) {
		return ModeEnforce
	}
	return ModeObserve
}

// StrikeCounter counts consecutive probe or call failures (caller-synchronized).
type StrikeCounter struct{ count int }

// RecordFailure increments the count and reports whether threshold (> 0) was reached.
func (s *StrikeCounter) RecordFailure(threshold int) (count int, tripped bool) {
	s.count++
	return s.count, threshold > 0 && s.count >= threshold
}

func (s *StrikeCounter) Reset()     { s.count = 0 }
func (s *StrikeCounter) Count() int { return s.count }

// PruneSince drops timestamps strictly before cutoff, reusing ts's backing array.
func PruneSince(ts []time.Time, cutoff time.Time) []time.Time {
	out := ts[:0]
	for _, t := range ts {
		if !t.Before(cutoff) {
			out = append(out, t)
		}
	}
	return out
}

// OOMBackoff computes exponential backoff for the kills-th suspected OOM exit.
func OOMBackoff(kills int, first, last time.Duration) time.Duration {
	if kills <= 1 {
		return min(first, last)
	}
	d := first
	for i := 1; i < kills; i++ {
		if d >= last/2 {
			return last
		}
		d *= 2
	}
	return min(d, last)
}

// RestartConfig configures sliding-window crash/OOM circuit breaking and backoff.
type RestartConfig struct {
	restartFirst, restartLast, ranAWhile    time.Duration
	oomRestartFirst, oomRestartLast         time.Duration
	crashWindow                             time.Duration
	oomBreakerThreshold, crashBreakerThresh int
}

func DefaultRestartConfig() RestartConfig {
	return RestartConfig{
		restartFirst: 2 * time.Second, restartLast: 5 * time.Minute, ranAWhile: time.Minute,
		oomRestartFirst: 30 * time.Second, oomRestartLast: 30 * time.Minute, crashWindow: 15 * time.Minute,
		oomBreakerThreshold: 3, crashBreakerThresh: 6,
	}
}

func (c RestartConfig) WithBackoff(first, last, ranAWhile time.Duration) RestartConfig {
	c.restartFirst, c.restartLast, c.ranAWhile = first, last, ranAWhile
	return c
}

func (c RestartConfig) WithOOMBackoff(first, last time.Duration) RestartConfig {
	c.oomRestartFirst, c.oomRestartLast = first, last
	return c
}

func (c RestartConfig) WithCrashWindow(window time.Duration) RestartConfig {
	c.crashWindow = window
	return c
}

func (c RestartConfig) WithBreakers(oomThreshold, crashThreshold int) RestartConfig {
	c.oomBreakerThreshold, c.crashBreakerThresh = oomThreshold, crashThreshold
	return c
}

// RestartDecision is the action produced by RestartTracker.RecordExit.
type RestartDecision struct {
	paused, suspectedOOM    bool
	signal                  string
	oomKills, recentCrashes int
	again                   time.Duration
	nextRetryAt, lastExitAt time.Time
}

func (d RestartDecision) Paused() bool           { return d.paused }
func (d RestartDecision) SuspectedOOM() bool     { return d.suspectedOOM }
func (d RestartDecision) Signal() string         { return d.signal }
func (d RestartDecision) OOMKills() int          { return d.oomKills }
func (d RestartDecision) RecentCrashes() int     { return d.recentCrashes }
func (d RestartDecision) Again() time.Duration   { return d.again }
func (d RestartDecision) NextRetryAt() time.Time { return d.nextRetryAt }
func (d RestartDecision) LastExitAt() time.Time  { return d.lastExitAt }

// RestartTracker tracks sliding-window rapid crashes and suspected-OOM kills.
type RestartTracker struct {
	wait                 time.Duration
	waitInit             bool
	oomExits, rapidExits []time.Time
}

func (t *RestartTracker) Reset()     { t.wait, t.waitInit, t.oomExits, t.rapidExits = 0, false, nil, nil }
func (t *RestartTracker) ResetWait() { t.wait, t.waitInit = 0, false }

// RecordExit records one unexpected exit. Suspected OOM exits never reset OOM
// backoff even when ran >= ranAWhile so slow leaks still trip the OOM breaker.
func (t *RestartTracker) RecordExit(now time.Time, ran time.Duration, suspectedOOM bool, signal string, cfg RestartConfig) RestartDecision {
	cutoff := now.Add(-cfg.crashWindow)
	t.oomExits = PruneSince(t.oomExits, cutoff)
	t.rapidExits = PruneSince(t.rapidExits, cutoff)
	if !t.waitInit {
		t.wait, t.waitInit = cfg.restartFirst, true
	}
	if suspectedOOM {
		t.oomExits = append(t.oomExits, now)
		kills := len(t.oomExits)
		dec := RestartDecision{suspectedOOM: true, signal: signal, oomKills: kills, recentCrashes: len(t.rapidExits), lastExitAt: now}
		if cfg.oomBreakerThreshold > 0 && kills >= cfg.oomBreakerThreshold {
			dec.paused = true
		} else {
			dec.again = OOMBackoff(kills, cfg.oomRestartFirst, cfg.oomRestartLast)
			dec.nextRetryAt = now.Add(dec.again)
		}
		return dec
	}
	if ran >= cfg.ranAWhile {
		t.wait = cfg.restartFirst
	} else {
		t.rapidExits = append(t.rapidExits, now)
	}
	dec := RestartDecision{signal: signal, oomKills: len(t.oomExits), recentCrashes: len(t.rapidExits), lastExitAt: now}
	if cfg.crashBreakerThresh > 0 && len(t.rapidExits) >= cfg.crashBreakerThresh {
		dec.paused = true
	} else {
		dec.again = t.wait
		dec.nextRetryAt = now.Add(dec.again)
		t.wait = min(t.wait*2, cfg.restartLast)
	}
	return dec
}

// ClockSample captures both wall-clock time (monotonic stripped) and monotonic
// offset from a common epoch for deterministic sleep-gap detection.
type ClockSample struct {
	wall time.Time
	mono time.Duration
}

// NewClockSample constructs a ClockSample, stripping any Go monotonic reading
// from wall so wall-clock subtraction stays pure wall time.
func NewClockSample(wall time.Time, mono time.Duration) ClockSample {
	return ClockSample{wall: wall.Round(0), mono: mono}
}

var processEpoch = time.Now()

// SystemClock samples the host wall clock and Go monotonic clock relative to process start.
func SystemClock() ClockSample {
	now := time.Now()
	return ClockSample{wall: now.Round(0), mono: now.Sub(processEpoch)}
}

// DetectSleepGap detects laptop sleep, wall-clock jumps, and SIGSTOP/VM pauses
// via wall-vs-monotonic divergence, backward wall jumps, or monotonic overrun.
func DetectSleepGap(prev, curr ClockSample, expectedMax, threshold time.Duration) bool {
	if prev.wall.IsZero() && prev.mono == 0 {
		return false
	}
	if threshold <= 0 {
		threshold = DefaultSleepGapThreshold
	}
	wallDelta := curr.wall.Sub(prev.wall)
	monoDelta := curr.mono - prev.mono
	if monoDelta < 0 || wallDelta <= -threshold || wallDelta-monoDelta >= threshold || monoDelta-wallDelta >= threshold {
		return true
	}
	return expectedMax > 0 && monoDelta >= expectedMax+threshold
}

// MonitorConfig configures a liveness Monitor.
type MonitorConfig struct {
	mode                                      Mode
	threshold, recoverSuccesses               int
	expectedMax, sleepGapThreshold, wakeGrace time.Duration
	clock                                     func() ClockSample
}

func DefaultMonitorConfig() MonitorConfig {
	return MonitorConfig{
		mode: ModeObserve, threshold: DefaultThreshold, recoverSuccesses: DefaultRecoverSuccesses,
		expectedMax: DefaultExpectedMax, sleepGapThreshold: DefaultSleepGapThreshold,
		wakeGrace: DefaultWakeGrace, clock: SystemClock,
	}
}

func (c MonitorConfig) WithMode(mode Mode) MonitorConfig              { c.mode = mode; return c }
func (c MonitorConfig) WithThreshold(n int) MonitorConfig             { c.threshold = n; return c }
func (c MonitorConfig) WithRecoverSuccesses(n int) MonitorConfig      { c.recoverSuccesses = n; return c }
func (c MonitorConfig) WithExpectedMax(d time.Duration) MonitorConfig { c.expectedMax = d; return c }
func (c MonitorConfig) WithSleepGapThreshold(d time.Duration) MonitorConfig {
	c.sleepGapThreshold = d
	return c
}
func (c MonitorConfig) WithWakeGrace(d time.Duration) MonitorConfig   { c.wakeGrace = d; return c }
func (c MonitorConfig) WithClock(fn func() ClockSample) MonitorConfig { c.clock = fn; return c }

func (c MonitorConfig) normalized() MonitorConfig {
	if c.mode != ModeEnforce {
		c.mode = ModeObserve
	}
	if c.threshold <= 0 {
		c.threshold = DefaultThreshold
	}
	if c.recoverSuccesses <= 0 {
		c.recoverSuccesses = DefaultRecoverSuccesses
	}
	if c.sleepGapThreshold <= 0 {
		c.sleepGapThreshold = DefaultSleepGapThreshold
	}
	if c.wakeGrace < 0 {
		c.wakeGrace = 0
	}
	if c.clock == nil {
		c.clock = SystemClock
	}
	return c
}

// Transition describes the outcome of one RecordSuccess or RecordFailure call.
type Transition struct {
	from, to                          State
	mode                              Mode
	strikes                           int
	actionQuarantine, wouldQuarantine bool
	sleepGap, inWakeGrace, recovered  bool
	falseAliveDuration, stallDuration time.Duration
}

func (t Transition) From() State                       { return t.from }
func (t Transition) To() State                         { return t.to }
func (t Transition) Changed() bool                     { return t.from != t.to }
func (t Transition) Mode() Mode                        { return t.mode }
func (t Transition) Strikes() int                      { return t.strikes }
func (t Transition) ActionQuarantine() bool            { return t.actionQuarantine }
func (t Transition) WouldQuarantine() bool             { return t.wouldQuarantine }
func (t Transition) SleepGap() bool                    { return t.sleepGap }
func (t Transition) InWakeGrace() bool                 { return t.inWakeGrace }
func (t Transition) Recovered() bool                   { return t.recovered }
func (t Transition) FalseAliveDuration() time.Duration { return t.falseAliveDuration }
func (t Transition) StallDuration() time.Duration      { return t.stallDuration }

// MonitorSnapshot is a consistent read-only view of a Monitor's state and counters.
type MonitorSnapshot struct {
	current                                                   State
	mode                                                      Mode
	strikes, recoveryStreak                                   int
	wouldQuarantineCount, quarantineCount, sleepGapCount      int
	inWakeGrace                                               bool
	falseAliveDuration, lastStallDuration, totalFalseAliveDur time.Duration
}

func (s MonitorSnapshot) State() State                           { return s.current }
func (s MonitorSnapshot) Mode() Mode                             { return s.mode }
func (s MonitorSnapshot) Strikes() int                           { return s.strikes }
func (s MonitorSnapshot) WouldQuarantineCount() int              { return s.wouldQuarantineCount }
func (s MonitorSnapshot) QuarantineCount() int                   { return s.quarantineCount }
func (s MonitorSnapshot) SleepGapCount() int                     { return s.sleepGapCount }
func (s MonitorSnapshot) InWakeGrace() bool                      { return s.inWakeGrace }
func (s MonitorSnapshot) FalseAliveDuration() time.Duration      { return s.falseAliveDuration }
func (s MonitorSnapshot) LastStallDuration() time.Duration       { return s.lastStallDuration }
func (s MonitorSnapshot) TotalFalseAliveDuration() time.Duration { return s.totalFalseAliveDur }

// Monitor implements the healthy -> suspect -> quarantined -> recovering state
// machine with sleep-gap forgiveness and observe-first safety.
type Monitor struct {
	mu                                                    sync.Mutex
	cfg                                                   MonitorConfig
	current                                               State
	strikes                                               StrikeCounter
	recoveryStreak                                        int
	lastSample                                            ClockSample
	hasSample, graceActive, stallActive, wouldQuarantined bool
	graceUntil, stallStart                                time.Duration
	wouldQuarantineCount, quarantineCount, sleepGapCount  int
	lastStallDuration, totalFalseAliveDuration            time.Duration
}

func NewMonitor(cfg MonitorConfig) *Monitor {
	norm := cfg.normalized()
	return &Monitor{cfg: norm, current: StateHealthy, lastSample: norm.clock(), hasSample: true}
}

// Now samples the monitor's configured clock (used to bracket probe RPC calls).
func (m *Monitor) Now() ClockSample { return m.cfg.clock() }

func (m *Monitor) State() State { m.mu.Lock(); defer m.mu.Unlock(); return m.current }

// Quarantined reports whether enforcement has quarantined the target (always false in ModeObserve).
func (m *Monitor) Quarantined() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cfg.mode == ModeEnforce && m.current == StateQuarantined
}

// RecordSkipped advances the sleep-gap reference clock when a probe is skipped.
// If host sleep occurred while probes were skipped (e.g. during takeover),
// wakeGrace is still armed so post-wake probes are forgiven.
func (m *Monitor) RecordSkipped() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now, _, sleepGap := m.sampleLocked(ClockSample{}, 0)
	if sleepGap {
		m.onSleepGapLocked(now)
	}
}

func (m *Monitor) sampleLocked(started ClockSample, callTimeout time.Duration) (now, prev ClockSample, gap bool) {
	prev = m.lastSample
	now = m.cfg.clock()
	if m.hasSample && DetectSleepGap(prev, now, m.cfg.expectedMax, m.cfg.sleepGapThreshold) {
		gap = true
	} else if (!started.wall.IsZero() || started.mono != 0) && DetectSleepGap(started, now, callTimeout, m.cfg.sleepGapThreshold) {
		gap = true
	}
	m.lastSample, m.hasSample = now, true
	return now, prev, gap
}

func (m *Monitor) onSleepGapLocked(now ClockSample) {
	m.sleepGapCount++
	m.strikes.Reset()
	m.recoveryStreak = 0
	if m.cfg.wakeGrace > 0 {
		m.graceUntil, m.graceActive = now.mono+m.cfg.wakeGrace, true
	}
	if m.current == StateSuspect {
		m.current, m.stallActive, m.wouldQuarantined = StateHealthy, false, false
	}
}

// RecordSuccess clears wake grace immediately, resets strikes, and restores health.
func (m *Monitor) RecordSuccess() Transition {
	return m.RecordSuccessSince(ClockSample{}, 0)
}

// RecordSuccessSince is RecordSuccess bracketed by a pre-call ClockSample and call timeout.
func (m *Monitor) RecordSuccessSince(started ClockSample, callTimeout time.Duration) Transition {
	m.mu.Lock()
	defer m.mu.Unlock()
	prevValid := m.hasSample
	now, prevSample, sleepGap := m.sampleLocked(started, callTimeout)
	if sleepGap {
		m.sleepGapCount++
	}
	m.graceActive, m.graceUntil = false, 0
	m.strikes.Reset()
	prev := m.current
	if m.current == StateHealthy {
		return Transition{from: prev, to: StateHealthy, mode: m.cfg.mode, sleepGap: sleepGap}
	}
	endMono := now.mono
	if sleepGap && prevValid && prevSample.mono < endMono {
		// Exclude host sleep / VM pause span from runtime stall accounting.
		endMono = prevSample.mono
	}
	if m.current == StateSuspect {
		m.current = StateHealthy
		stallDur := m.elapsedStallAtLocked(endMono)
		m.lastStallDuration = stallDur
		var falseAlive time.Duration
		if m.wouldQuarantined {
			falseAlive = stallDur
			m.totalFalseAliveDuration += falseAlive
		}
		m.stallActive, m.wouldQuarantined = false, false
		return Transition{from: prev, to: StateHealthy, mode: m.cfg.mode, sleepGap: sleepGap, recovered: true, stallDuration: stallDur, falseAliveDuration: falseAlive}
	}
	m.recoveryStreak++
	if m.recoveryStreak >= m.cfg.recoverSuccesses {
		m.current, m.recoveryStreak = StateHealthy, 0
		stallDur := m.elapsedStallAtLocked(endMono)
		m.lastStallDuration = stallDur
		m.totalFalseAliveDuration += stallDur
		m.stallActive, m.wouldQuarantined = false, false
		return Transition{from: prev, to: StateHealthy, mode: m.cfg.mode, sleepGap: sleepGap, recovered: true, stallDuration: stallDur, falseAliveDuration: stallDur}
	}
	m.current = StateRecovering
	return Transition{from: prev, to: StateRecovering, mode: m.cfg.mode, sleepGap: sleepGap}
}

// RecordFailure records a timed-out/failed probe, forgiving sleep gaps and wake grace.
func (m *Monitor) RecordFailure() Transition {
	return m.RecordFailureSince(ClockSample{}, 0)
}

// RecordFailureSince is RecordFailure bracketed by a pre-call ClockSample and call timeout.
func (m *Monitor) RecordFailureSince(started ClockSample, callTimeout time.Duration) Transition {
	m.mu.Lock()
	defer m.mu.Unlock()
	now, _, sleepGap := m.sampleLocked(started, callTimeout)
	prev := m.current
	if sleepGap {
		m.onSleepGapLocked(now)
		return Transition{from: prev, to: m.current, mode: m.cfg.mode, sleepGap: true, inWakeGrace: m.graceActive}
	}
	if m.graceActive {
		if now.mono < m.graceUntil {
			return Transition{from: prev, to: m.current, mode: m.cfg.mode, inWakeGrace: true}
		}
		m.graceActive, m.graceUntil = false, 0
	}
	count, tripped := m.strikes.RecordFailure(m.cfg.threshold)
	m.recoveryStreak = 0
	if !m.stallActive {
		m.stallStart, m.stallActive = now.mono, true
	}
	if m.cfg.mode != ModeEnforce {
		if m.current == StateHealthy {
			m.current = StateSuspect
		}
		would := false
		if tripped && !m.wouldQuarantined {
			m.wouldQuarantined, would = true, true
			m.wouldQuarantineCount++
		}
		return Transition{
			from: prev, to: m.current, mode: m.cfg.mode, strikes: count, wouldQuarantine: would,
			stallDuration: m.elapsedStallAtLocked(now.mono), falseAliveDuration: m.currentFalseAliveLocked(now),
		}
	}
	action := false
	if m.current == StateRecovering || (m.current != StateQuarantined && tripped) {
		m.current, action = StateQuarantined, true
		m.quarantineCount++
	} else if m.current != StateQuarantined {
		m.current = StateSuspect
	}
	return Transition{
		from: prev, to: m.current, mode: m.cfg.mode, strikes: count, actionQuarantine: action,
		stallDuration: m.elapsedStallAtLocked(now.mono), falseAliveDuration: m.currentFalseAliveLocked(now),
	}
}

// Snapshot returns a consistent point-in-time summary of the monitor's state.
func (m *Monitor) Snapshot() MonitorSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.cfg.clock()
	return MonitorSnapshot{
		current: m.current, mode: m.cfg.mode, strikes: m.strikes.Count(), recoveryStreak: m.recoveryStreak,
		wouldQuarantineCount: m.wouldQuarantineCount, quarantineCount: m.quarantineCount, sleepGapCount: m.sleepGapCount,
		inWakeGrace:        m.graceActive && now.mono < m.graceUntil,
		falseAliveDuration: m.currentFalseAliveLocked(now), lastStallDuration: m.lastStallDuration,
		totalFalseAliveDur: m.totalFalseAliveDuration,
	}
}

func (m *Monitor) elapsedStallAtLocked(endMono time.Duration) time.Duration {
	if !m.stallActive || endMono <= m.stallStart {
		return 0
	}
	return endMono - m.stallStart
}

func (m *Monitor) currentFalseAliveLocked(now ClockSample) time.Duration {
	if !m.stallActive || (!m.wouldQuarantined && m.current != StateQuarantined && m.current != StateRecovering) {
		return 0
	}
	return m.elapsedStallAtLocked(now.mono)
}

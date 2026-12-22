package models

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models/fallback"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Background API purpose error-rate circuit breaker & configured fallback routing.
//
// Each (purpose, provider, model) tuple maintains a thread-safe sliding-window ring buffer of the last
// purposeCircuitWindow calls (default 20). Caller cancellations (context.Canceled), model refusals and unconfigured
// errors are excluded so user aborts and content declines never trip a healthy model. Once at least
// purposeCircuitMinSamples (default 10) calls have been observed and the failure rate strictly exceeds 20% (failures*5
// > calls), the circuit opens for purposeCircuitCooldown (default 15m):
//   - Traffic automatically routes to the first explicitly configured healthy direct-API fallback provider/model
//     (never silently spawning unconfigured CLI model.run or burning local CLI quota).
//   - A deduplicated, rate-limited operational alert is recorded and logged (at most once per alertCooldown).
//   - After cooldown, a single generation-tagged half-open probe is admitted on the primary (and likewise on a
//     previously tripped fallback); success closes the circuit and restores traffic, while failure re-opens the
//     circuit for another cooldown window.

const (
	PurposeFallbacksKey            = "assistant.purpose_fallbacks"
	PurposeCircuitWindow           = 20
	PurposeCircuitMinSamples       = 10
	PurposeCircuitFailNum          = 1
	PurposeCircuitFailDen          = 5 // strictly > 20% (failures * 5 > count)
	PurposeCircuitCooldown         = 15 * time.Minute
	purposeCircuitAlertCooldown    = 30 * time.Minute
	purposeCircuitProbeTimeout     = 5 * time.Minute
	purposeCircuitAlertCap         = 64
	purposeHealthMaxEntries        = 256
	MaxPurposeFallbackKeys         = 64
	maxPurposeFallbacks            = 8
	LauncherCooldownInitial        = 30 * time.Second
	LauncherCooldownMax            = 5 * time.Minute
	launcherCooldownStreakWindow   = 15 * time.Minute
	launcherProbeTimeoutDefault    = 2 * time.Minute
	launcherRateLimitTripThreshold = 2
)

const (
	purposeRoutePrimary = iota
	purposeRouteFallback
	PurposeRouteProbe
)

type PurposeHealthKey struct {
	Purpose  string
	Provider string
	Model    string
}

type PurposeHealthEntry struct {
	Ring             []bool `json:"-"` // true = failed, false = succeeded
	head             int
	count            int
	failures         int
	totalCalls       int64
	totalFailures    int64
	State            assistantwire.PurposeCircuitState `json:"-"`
	openedAt         time.Time
	OpenUntil        time.Time `json:"-"`
	recoveredAt      time.Time
	lastUsedAt       time.Time
	Probing          bool `json:"-"`
	probeStartedAt   time.Time
	probeSeq         uint64
	TripCount        int `json:"-"`
	fallbackRoutes   int64
	activeFallback   string
	fallbackLogged   bool
	lastFailure      string
	lastFailureKind  assistantwire.PurposeFailureKind
	lastFailedAt     time.Time
	lastAlertAt      time.Time
	suppressedAlerts int
	seenObserved     map[string]struct{}
	observedStreak   int
	observedRateHits int
	observedCooldown bool
}

type providerModelKey struct {
	provider string
	model    string
}

type PurposeHealthBook struct {
	Mu                   sync.Mutex                               `json:"-"`
	Entries              map[PurposeHealthKey]*PurposeHealthEntry `json:"-"`
	providerRecoveredAt  map[providerModelKey]time.Time
	alerts               []assistantwire.PurposeHealthAlert
	Now                  func() time.Time                       `json:"-"`
	WindowSize           int                                    `json:"-"`
	MinSamples           int                                    `json:"-"`
	MaxEntries           int                                    `json:"-"`
	Cooldown             time.Duration                          `json:"-"`
	AlertCooldown        time.Duration                          `json:"-"`
	ProbeTimeout         time.Duration                          `json:"-"`
	LauncherCooldown     time.Duration                          `json:"-"`
	LauncherCooldownMax  time.Duration                          `json:"-"`
	LauncherProbeTimeout time.Duration                          `json:"-"`
	OnAlert              func(assistantwire.PurposeHealthAlert) `json:"-"`
}

func (b *PurposeHealthBook) clock() time.Time {
	if b.Now != nil {
		return b.Now().UTC()
	}
	return time.Now().UTC()
}

func (b *PurposeHealthBook) window() int {
	if b.WindowSize > 0 {
		return b.WindowSize
	}
	return PurposeCircuitWindow
}

func (b *PurposeHealthBook) minCount() int {
	if b.MinSamples > 0 {
		return b.MinSamples
	}
	return PurposeCircuitMinSamples
}

func (b *PurposeHealthBook) entryCap() int {
	if b.MaxEntries > 0 {
		return b.MaxEntries
	}
	return purposeHealthMaxEntries
}

func (b *PurposeHealthBook) openDuration() time.Duration {
	if b.Cooldown > 0 {
		return b.Cooldown
	}
	return PurposeCircuitCooldown
}

func (b *PurposeHealthBook) alertInterval() time.Duration {
	if b.AlertCooldown > 0 {
		return b.AlertCooldown
	}
	return purposeCircuitAlertCooldown
}

func (b *PurposeHealthBook) maxProbeDuration() time.Duration {
	if b.ProbeTimeout > 0 {
		return b.ProbeTimeout
	}
	return purposeCircuitProbeTimeout
}

func (b *PurposeHealthBook) launcherCooldown() time.Duration {
	if b.LauncherCooldown > 0 {
		return b.LauncherCooldown
	}
	return LauncherCooldownInitial
}

func (b *PurposeHealthBook) launcherCooldownCap() time.Duration {
	capDur := LauncherCooldownMax
	if b.LauncherCooldownMax > 0 {
		capDur = b.LauncherCooldownMax
	}
	if initial := b.launcherCooldown(); capDur < initial {
		return initial
	}
	return capDur
}

func (b *PurposeHealthBook) launcherCooldownDelay(streak int) time.Duration {
	delay := b.launcherCooldown()
	capDur := b.launcherCooldownCap()
	for n := 1; n < streak && delay < capDur; n++ {
		if delay > capDur/2 {
			return capDur
		}
		delay *= 2
	}
	return min(delay, capDur)
}

func (b *PurposeHealthBook) launcherProbeLimit() time.Duration {
	if b.LauncherProbeTimeout > 0 {
		return b.LauncherProbeTimeout
	}
	if b.ProbeTimeout > 0 {
		return b.ProbeTimeout
	}
	return launcherProbeTimeoutDefault
}

func (b *PurposeHealthBook) probeDurationFor(e *PurposeHealthEntry) time.Duration {
	if e != nil && e.observedCooldown {
		return b.launcherProbeLimit()
	}
	return b.maxProbeDuration()
}

func (b *PurposeHealthBook) evictOldestLocked() {
	if len(b.Entries) == 0 {
		return
	}
	pick := func(closedOnly bool) (PurposeHealthKey, bool) {
		var victim PurposeHealthKey
		var victimAt time.Time
		found := false
		for k, e := range b.Entries {
			if closedOnly && e.State != assistantwire.PurposeCircuitClosed {
				continue
			}
			if !found || e.lastUsedAt.Before(victimAt) || (e.lastUsedAt.Equal(victimAt) && purposeHealthKeyLess(k, victim)) {
				victim, victimAt, found = k, e.lastUsedAt, true
			}
		}
		return victim, found
	}
	if victim, ok := pick(true); ok {
		delete(b.Entries, victim)
		return
	}
	if victim, ok := pick(false); ok {
		delete(b.Entries, victim)
	}
}

func purposeHealthKeyLess(a, b PurposeHealthKey) bool {
	if a.Purpose != b.Purpose {
		return a.Purpose < b.Purpose
	}
	if a.Provider != b.Provider {
		return a.Provider < b.Provider
	}
	return a.Model < b.Model
}

func (b *PurposeHealthBook) entryLocked(key PurposeHealthKey, now time.Time) *PurposeHealthEntry {
	if b.Entries == nil {
		b.Entries = map[PurposeHealthKey]*PurposeHealthEntry{}
	}
	e := b.Entries[key]
	if e == nil {
		for len(b.Entries) >= b.entryCap() {
			b.evictOldestLocked()
		}
		e = &PurposeHealthEntry{
			Ring:       make([]bool, b.window()),
			State:      assistantwire.PurposeCircuitClosed,
			lastUsedAt: now,
		}
		b.Entries[key] = e
	} else {
		e.lastUsedAt = now
	}
	return e
}

func (e *PurposeHealthEntry) push(failed bool) {
	if len(e.Ring) == 0 {
		return
	}
	if e.count < len(e.Ring) {
		e.Ring[e.head] = failed
		e.head = (e.head + 1) % len(e.Ring)
		e.count++
		if failed {
			e.failures++
		}
		return
	}
	if e.Ring[e.head] {
		e.failures--
	}
	e.Ring[e.head] = failed
	if failed {
		e.failures++
	}
	e.head = (e.head + 1) % len(e.Ring)
}

func (e *PurposeHealthEntry) rate() float64 {
	if e.count == 0 {
		return 0
	}
	return float64(e.failures) / float64(e.count)
}

func (e *PurposeHealthEntry) resetRecovered(now time.Time) {
	clear(e.Ring)
	if len(e.Ring) > 0 {
		e.Ring[0] = false
		e.head = 1 % len(e.Ring)
		e.count = 1
	} else {
		e.head = 0
		e.count = 0
	}
	e.failures = 0
	e.State = assistantwire.PurposeCircuitClosed
	e.OpenUntil = time.Time{}
	e.Probing = false
	e.probeStartedAt = time.Time{}
	e.activeFallback = ""
	e.fallbackLogged = false
	e.recoveredAt = now
	e.lastAlertAt = time.Time{}
	e.suppressedAlerts = 0
	e.observedStreak = 0
	e.observedRateHits = 0
	e.observedCooldown = false
}

func (e *PurposeHealthEntry) snapshot(key PurposeHealthKey) assistantwire.PurposeModelHealth {
	state := e.State
	if state == "" {
		state = assistantwire.PurposeCircuitClosed
	}
	return assistantwire.PurposeModelHealth{
		Purpose:         key.Purpose,
		Provider:        key.Provider,
		Model:           key.Model,
		State:           state,
		WindowCalls:     e.count,
		WindowFailures:  e.failures,
		FailureRate:     e.rate(),
		TotalCalls:      e.totalCalls,
		TotalFailures:   e.totalFailures,
		TripCount:       e.TripCount,
		FallbackRoutes:  e.fallbackRoutes,
		ActiveFallback:  e.activeFallback,
		LastFailure:     e.lastFailure,
		LastFailureKind: e.lastFailureKind,
		OpenedAt:        e.openedAt,
		OpenUntil:       e.OpenUntil,
		RecoveredAt:     e.recoveredAt,
	}
}

func (b *PurposeHealthBook) emitAlertLocked(key PurposeHealthKey, e *PurposeHealthEntry, now time.Time) (*assistantwire.PurposeHealthAlert, func(assistantwire.PurposeHealthAlert)) {
	if !e.lastAlertAt.IsZero() && now.Sub(e.lastAlertAt) < b.alertInterval() {
		e.suppressedAlerts++
		return nil, nil
	}
	alert := assistantwire.PurposeHealthAlert{
		Purpose:        key.Purpose,
		Provider:       key.Provider,
		Model:          key.Model,
		State:          e.State,
		WindowCalls:    e.count,
		WindowFailures: e.failures,
		FailureRate:    e.rate(),
		Fallback:       e.activeFallback,
		LastFailure:    e.lastFailure,
		At:             now,
		Suppressed:     e.suppressedAlerts,
	}
	e.lastAlertAt = now
	e.suppressedAlerts = 0
	b.alerts = append(b.alerts, alert)
	if len(b.alerts) > purposeCircuitAlertCap {
		b.alerts = b.alerts[len(b.alerts)-purposeCircuitAlertCap:]
	}
	return &alert, b.OnAlert
}

// Acquire decides whether a call for key should go to the primary, route to a configured fallback, or run as the
// single generation-tagged half-open recovery probe.
func (b *PurposeHealthBook) Acquire(key PurposeHealthKey) (int, uint64) {
	if key.Purpose == "" || key.Provider == "" {
		return purposeRoutePrimary, 0
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	e := b.Entries[key]
	if e == nil || e.State == assistantwire.PurposeCircuitClosed {
		return purposeRoutePrimary, 0
	}
	now := b.clock()
	e.lastUsedAt = now
	switch e.State {
	case assistantwire.PurposeCircuitOpen:
		if !now.Before(e.OpenUntil) {
			e.State = assistantwire.PurposeCircuitHalfOpen
			e.Probing = true
			e.probeStartedAt = now
			e.probeSeq++
			return PurposeRouteProbe, e.probeSeq
		}
		return purposeRouteFallback, 0
	case assistantwire.PurposeCircuitHalfOpen:
		if !e.Probing || (!e.probeStartedAt.IsZero() && now.Sub(e.probeStartedAt) >= b.probeDurationFor(e)) {
			e.Probing = true
			e.probeStartedAt = now
			e.probeSeq++
			return PurposeRouteProbe, e.probeSeq
		}
		return purposeRouteFallback, 0
	default:
		return purposeRoutePrimary, 0
	}
}

// AcquireFallback checks whether fallback key is usable right now: Closed runs normally; an Open/HalfOpen fallback
// whose cooldown has expired admits a single half-open recovery probe so tripped fallbacks can recover automatically.
func (b *PurposeHealthBook) AcquireFallback(key PurposeHealthKey) (usable bool, isProbe bool, probeToken uint64) {
	decision, token := b.Acquire(key)
	switch decision {
	case purposeRoutePrimary:
		return true, false, 0
	case PurposeRouteProbe:
		return true, true, token
	default:
		return false, false, 0
	}
}

// isCoolingDown reports whether key is currently open/half-open and NOT eligible to probe right now.
func (b *PurposeHealthBook) isCoolingDown(key PurposeHealthKey) bool {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	e := b.Entries[key]
	if e == nil || e.State == assistantwire.PurposeCircuitClosed {
		return false
	}
	now := b.clock()
	switch e.State {
	case assistantwire.PurposeCircuitOpen:
		return now.Before(e.OpenUntil)
	case assistantwire.PurposeCircuitHalfOpen:
		return e.Probing && !e.probeStartedAt.IsZero() && now.Sub(e.probeStartedAt) < b.probeDurationFor(e)
	default:
		return false
	}
}

// ReleaseProbe clears an in-flight half-open probe that did not execute against the upstream (e.g. local pause,
// caller cancellation, or panic) iff its generation token still matches the active probe.
func (b *PurposeHealthBook) ReleaseProbe(key PurposeHealthKey, probeToken uint64) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if e := b.Entries[key]; e != nil && e.Probing && (probeToken == 0 || e.probeSeq == probeToken) {
		e.Probing = false
		e.probeStartedAt = time.Time{}
		if e.State == assistantwire.PurposeCircuitHalfOpen {
			e.State = assistantwire.PurposeCircuitOpen
		}
	}
}

// deferProbeUntil releases the active half-open probe and advances openUntil (e.g. when the primary is locally held
// by ai.Held or its ViaMachine is offline), preventing an infinite local probe loop that bypasses healthy fallbacks.
func (b *PurposeHealthBook) deferProbeUntil(key PurposeHealthKey, probeToken uint64, until time.Time) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	e := b.Entries[key]
	if e == nil || !e.Probing || (probeToken != 0 && e.probeSeq != probeToken) {
		return
	}
	now := b.clock()
	e.Probing = false
	e.probeStartedAt = time.Time{}
	e.State = assistantwire.PurposeCircuitOpen
	e.lastUsedAt = now
	nextUntil := until.UTC()
	if nextUntil.IsZero() || !nextUntil.After(now) {
		if e.observedCooldown {
			nextUntil = now.Add(b.launcherCooldown())
		} else {
			nextUntil = now.Add(b.openDuration())
		}
	}
	if nextUntil.After(e.OpenUntil) {
		e.OpenUntil = nextUntil
	}
}

// clearActiveFallback clears any recorded active fallback label when a tripped primary falls back to degraded passthrough.
func (b *PurposeHealthBook) clearActiveFallback(primary PurposeHealthKey) {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if e := b.Entries[primary]; e != nil && e.activeFallback != "" {
		e.activeFallback = ""
		e.fallbackLogged = false
	}
}

// purposeFailureKind is what err, a purpose's failed call, ran into (#20353).
func purposeFailureKind(err error) assistantwire.PurposeFailureKind {
	return purposeFailureKindFor(err, ai.HTTPStatus(err))
}

// purposeFailureKindFor tells the kind from the error and the HTTP status of the answer it failed on (0 for none),
// never from the error's text.
func purposeFailureKindFor(err error, status int) assistantwire.PurposeFailureKind {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		return assistantwire.PurposeFailureTimeout
	case errors.Is(err, ai.ErrTruncated) || errors.Is(err, ai.ErrNoObject) || errors.Is(err, ai.ErrUnterminated):
		return assistantwire.PurposeFailureTruncated
	case status == http.StatusTooManyRequests || status == 529: // 529: Anthropic's "overloaded"
		return assistantwire.PurposeFailureRateLimit
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return assistantwire.PurposeFailureAuth
	case status >= 500 || status == 0 && ai.Transient(err):
		return assistantwire.PurposeFailureUpstream
	default:
		return assistantwire.PurposeFailureOther
	}
}

// purposeFailureReason builds the circuit record's LastFailure text: ai.LogReason plus, when the failure was a
// structured JSON gateway error, a sanitized summary of error.message (at most 120 runes, never a raw body; #18514).
func purposeFailureReason(err error) string {
	reason := textfmt.Clip(textfmt.OneLine(ai.LogReason(err)), 200)
	if summary := ai.GatewayErrorMessage(err); summary != "" {
		if reason == "" {
			return summary
		}
		return reason + ": " + summary
	}
	return reason
}

// purposeCircuitExcluded reports whether err is an expected outcome of this request rather than evidence that the
// provider or model channel is unhealthy. Every Record mode (normal, half-open probe and degraded passthrough) applies
// it before accounting, so a request-level outcome cannot open or re-open the circuit.
func purposeCircuitExcluded(err error) bool {
	return errors.Is(err, context.Canceled) ||
		errors.Is(err, ai.ErrRefused) ||
		ai.IsNotConfigured(err) ||
		ai.IsImageInputUnsupported(err)
}

// Record observes one finished call for key. Outcomes named by purposeCircuitExcluded stay out of the error-rate
// window in every mode and cleanly release any matching half-open probe.
func (b *PurposeHealthBook) Record(key PurposeHealthKey, err error, isProbe bool, probeToken uint64, degradedPassthrough bool, logf func(string, ...any)) {
	if key.Purpose == "" || key.Provider == "" {
		return
	}
	if purposeCircuitExcluded(err) {
		if isProbe {
			b.ReleaseProbe(key, probeToken)
		}
		return
	}

	var (
		alert     *assistantwire.PurposeHealthAlert
		hook      func(assistantwire.PurposeHealthAlert)
		recovered bool
	)

	b.Mu.Lock()
	now := b.clock()
	e := b.entryLocked(key, now)
	errReason, errKind := "", assistantwire.PurposeFailureKind("")
	if err != nil {
		errReason = purposeFailureReason(err)
		errKind = purposeFailureKind(err)
	}

	switch {
	case isProbe:
		if !e.Probing || (probeToken != 0 && e.probeSeq != probeToken) {
			b.Mu.Unlock()
			return
		}
		e.Probing = false
		e.probeStartedAt = time.Time{}
		e.totalCalls++
		if err == nil {
			e.resetRecovered(now)
			recovered = true
		} else {
			e.push(true)
			e.totalFailures++
			e.lastFailedAt = now
			e.lastFailure = errReason
			e.lastFailureKind = errKind
			e.State = assistantwire.PurposeCircuitOpen
			e.OpenUntil = now.Add(b.openDuration())
			e.TripCount++
			alert, hook = b.emitAlertLocked(key, e, now)
		}
	case degradedPassthrough:
		e.totalCalls++
		if err != nil {
			e.totalFailures++
			e.lastFailedAt = now
			e.lastFailure = errReason
			e.lastFailureKind = errKind
			alert, hook = b.emitAlertLocked(key, e, now)
		} else if e.State == assistantwire.PurposeCircuitOpen && !now.Before(e.OpenUntil) {
			e.resetRecovered(now)
			recovered = true
		}
	default:
		failed := err != nil
		e.totalCalls++
		if !failed && e.State == assistantwire.PurposeCircuitOpen && !now.Before(e.OpenUntil) {
			// Defensive recovery for direct countedClient callers (e.g. candidate chains) so an expired open circuit
			// never stays permanently stuck in open once calls succeed again.
			e.resetRecovered(now)
			recovered = true
			break
		}
		e.push(failed)
		if failed {
			e.totalFailures++
			e.lastFailedAt = now
			e.lastFailure = errReason
			e.lastFailureKind = errKind
			if e.State == assistantwire.PurposeCircuitClosed &&
				e.count >= b.minCount() &&
				e.failures*PurposeCircuitFailDen > e.count*PurposeCircuitFailNum {
				e.State = assistantwire.PurposeCircuitOpen
				e.openedAt = now
				e.OpenUntil = now.Add(b.openDuration())
				e.TripCount++
				e.fallbackLogged = false
				alert, hook = b.emitAlertLocked(key, e, now)
			}
		}
	}
	b.Mu.Unlock()

	if recovered && logf != nil {
		logf("purpose_health recovered purpose=%q provider=%q model=%q", key.Purpose, key.Provider, key.Model)
	}
	if alert != nil {
		if logf != nil {
			logf("purpose_health alert purpose=%q provider=%q model=%q state=%s failures=%d/%d rate=%.1f%% fallback=%q suppressed=%d error=%q",
				alert.Purpose, alert.Provider, alert.Model, alert.State, alert.WindowFailures, alert.WindowCalls,
				alert.FailureRate*100, alert.Fallback, alert.Suppressed, alert.LastFailure)
		}
		if hook != nil {
			hook(*alert)
		}
	}
}

const maxObservedDedupKeys = 64

const (
	observedCooldownNone = iota
	observedCooldownImmediate
	observedCooldownRateLimit
)

func isAPIPurposeID(id string) bool {
	if isExtensionPurpose(id) {
		return true
	}
	if p, ok := builtinModelPurpose(id); ok {
		return p.Kind == "api"
	}
	return false
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func containsStatusToken(s, code string) bool {
	for i := 0; i < len(s); {
		j := strings.Index(s[i:], code)
		if j < 0 {
			return false
		}
		start := i + j
		end := start + len(code)
		leftOK := start == 0 || !isASCIIAlphaNum(s[start-1])
		rightOK := end == len(s) || !isASCIIAlphaNum(s[end])
		if leftOK && rightOK {
			return true
		}
		i = end
	}
	return false
}

func observedCooldownClass(kind assistantwire.PurposeFailureKind, reason string) int {
	if kind != assistantwire.PurposeFailureUpstream && kind != assistantwire.PurposeFailureRateLimit {
		return observedCooldownNone
	}
	low := strings.ToLower(reason)
	if kind == assistantwire.PurposeFailureUpstream ||
		strings.Contains(low, "no_account") ||
		strings.Contains(low, "no eligible upstream account") ||
		containsStatusToken(low, "529") ||
		strings.Contains(low, "overloaded") ||
		strings.Contains(low, "no capacity") {
		return observedCooldownImmediate
	}
	return observedCooldownRateLimit
}

func launcherModelMatches(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	return strings.EqualFold(a, b) || proto.SameLauncherModel(a, b)
}

func (b *PurposeHealthBook) noteProviderRecoveredLocked(provider, model string, at time.Time) {
	if provider == "" || at.IsZero() {
		return
	}
	key := providerModelKey{provider: provider, model: strings.ToLower(strings.TrimSpace(model))}
	if b.providerRecoveredAt == nil {
		b.providerRecoveredAt = map[providerModelKey]time.Time{}
	}
	if cur, ok := b.providerRecoveredAt[key]; ok {
		if at.After(cur) {
			b.providerRecoveredAt[key] = at
		}
		return
	}
	if len(b.providerRecoveredAt) >= b.entryCap() {
		var oldestKey providerModelKey
		var oldestAt time.Time
		first := true
		for k, ts := range b.providerRecoveredAt {
			if first || ts.Before(oldestAt) {
				oldestKey, oldestAt, first = k, ts, false
			}
		}
		if !first {
			delete(b.providerRecoveredAt, oldestKey)
		}
	}
	b.providerRecoveredAt[key] = at
}

// ProviderRecoveredAt returns the latest recorded launcher recovery timestamp for (provider, model)
// across all launcher purposes, keeping empty-model and explicit-model entries strictly isolated.
func (b *PurposeHealthBook) ProviderRecoveredAt(provider, model string) time.Time {
	if b == nil || provider == "" {
		return time.Time{}
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	if len(b.providerRecoveredAt) == 0 {
		return time.Time{}
	}
	norm := strings.ToLower(strings.TrimSpace(model))
	if norm == "" {
		return b.providerRecoveredAt[providerModelKey{provider: provider}]
	}
	best := b.providerRecoveredAt[providerModelKey{provider: provider, model: norm}]
	for k, ts := range b.providerRecoveredAt {
		if k.provider == provider && k.model != "" && launcherModelMatches(k.model, norm) && ts.After(best) {
			best = ts
		}
	}
	return best
}

// RecordObservedFailure records an upstream failure observed outside direct ai.Client calls
// (for example, a launcher session turn or start failure) into the purpose health book.
// For API-kind purposes it only records telemetry without opening an API circuit breaker.
// For launcher-kind purposes it applies a short, bounded per-(purpose, provider, model) cooldown
// immediately on 503 no_account / 529 overloaded / failed half-open probes, and after repeated
// consecutive 429 rate-limit observations within the streak window. When dedupKey is non-empty,
// repeated observations of the same turn are ignored so sweeps cannot double-count one failure.
func (b *PurposeHealthBook) RecordObservedFailure(key PurposeHealthKey, kind assistantwire.PurposeFailureKind, reason, dedupKey string, at time.Time, logf func(string, ...any)) bool {
	if b == nil || key.Purpose == "" || key.Provider == "" || reason == "" {
		return false
	}
	b.Mu.Lock()
	now := b.clock()
	if at.IsZero() {
		at = now
	} else {
		at = at.UTC()
	}
	usedAt := now
	if at.After(usedAt) {
		usedAt = at
	}
	e := b.entryLocked(key, usedAt)
	if dedupKey != "" {
		if e.seenObserved == nil {
			e.seenObserved = map[string]struct{}{}
		}
		if _, seen := e.seenObserved[dedupKey]; seen {
			b.Mu.Unlock()
			return false
		}
		if len(e.seenObserved) >= maxObservedDedupKeys {
			clear(e.seenObserved)
		}
		e.seenObserved[dedupKey] = struct{}{}
	}
	prevFailedAt := e.lastFailedAt
	e.totalCalls++
	e.totalFailures++
	e.push(true)
	if e.lastFailedAt.IsZero() || !at.Before(e.lastFailedAt) {
		e.lastFailedAt = at
		e.lastFailure = textfmt.Clip(textfmt.OneLine(reason), 240)
		e.lastFailureKind = kind
	}
	if !isAPIPurposeID(key.Purpose) && (e.recoveredAt.IsZero() || at.After(e.recoveredAt)) {
		class := observedCooldownClass(kind, reason)
		staleBeforeProbe := e.State == assistantwire.PurposeCircuitHalfOpen && e.Probing &&
			!e.probeStartedAt.IsZero() && at.Before(e.probeStartedAt)
		if !staleBeforeProbe && class != observedCooldownNone {
			wasProbing := e.State == assistantwire.PurposeCircuitHalfOpen && e.Probing &&
				(e.probeStartedAt.IsZero() || !at.Before(e.probeStartedAt))
			alreadyActiveOpen := e.State == assistantwire.PurposeCircuitOpen && now.Before(e.OpenUntil)
			shouldTrip := false
			switch {
			case wasProbing:
				shouldTrip = true
			case class == observedCooldownImmediate:
				e.observedRateHits = 0
				shouldTrip = true
			case class == observedCooldownRateLimit:
				if !prevFailedAt.IsZero() && now.Sub(prevFailedAt) > launcherCooldownStreakWindow {
					e.observedRateHits = 0
				}
				e.observedRateHits++
				if e.observedRateHits >= launcherRateLimitTripThreshold || alreadyActiveOpen {
					shouldTrip = true
				}
			}
			if shouldTrip {
				nextStreak := e.observedStreak
				if !alreadyActiveOpen {
					if (e.State == assistantwire.PurposeCircuitClosed && !e.openedAt.IsZero() && now.Sub(e.openedAt) > launcherCooldownStreakWindow) ||
						((e.State == assistantwire.PurposeCircuitOpen || e.State == assistantwire.PurposeCircuitHalfOpen) && !e.OpenUntil.IsZero() && now.Sub(e.OpenUntil) > launcherCooldownStreakWindow) {
						nextStreak = 0
					}
					nextStreak++
				}
				delay := b.launcherCooldownDelay(max(nextStreak, 1))
				base := now
				if !at.IsZero() && at.Before(now) {
					base = at
				}
				until := base.Add(delay)
				if until.After(now) {
					e.observedStreak = nextStreak
					e.State = assistantwire.PurposeCircuitOpen
					e.observedCooldown = true
					e.Probing = false
					e.probeStartedAt = time.Time{}
					if !alreadyActiveOpen {
						e.openedAt = now
						e.TripCount++
						e.fallbackLogged = false
					}
					if until.After(e.OpenUntil) {
						e.OpenUntil = until
					}
				}
			}
		}
	}
	b.Mu.Unlock()
	if logf != nil {
		logf("purpose_health observed_failure purpose=%q provider=%q model=%q kind=%s error=%q",
			key.Purpose, key.Provider, key.Model, kind, reason)
	}
	return true
}

// RecordObservedSuccess records a healthy completion for a launcher (purpose, provider, model) entry,
// closing any open or half-open short cooldown whose failure predates at and resetting backoff streaks.
// Empty-model and explicit-model entries remain strictly isolated.
func (b *PurposeHealthBook) RecordObservedSuccess(key PurposeHealthKey, at time.Time, logf func(string, ...any)) bool {
	if b == nil || key.Purpose == "" || key.Provider == "" || isAPIPurposeID(key.Purpose) {
		return false
	}
	var recoveredKeys []PurposeHealthKey
	b.Mu.Lock()
	now := b.clock()
	if at.IsZero() {
		at = now
	} else {
		at = at.UTC()
	}
	newerFailure := false
	recoverEntry := func(k PurposeHealthKey, e *PurposeHealthEntry, recordEvenIfClosed bool) {
		if e == nil {
			return
		}
		if !e.lastFailedAt.IsZero() && e.lastFailedAt.After(at) {
			newerFailure = true
			return
		}
		wasOpen := e.State != assistantwire.PurposeCircuitClosed || e.Probing
		if wasOpen || e.observedStreak > 0 || e.observedRateHits > 0 {
			e.totalCalls++
			e.lastUsedAt = now
			e.resetRecovered(at)
			if wasOpen {
				recoveredKeys = append(recoveredKeys, k)
			}
		} else if recordEvenIfClosed {
			e.totalCalls++
			e.push(false)
			e.lastUsedAt = now
			if at.After(e.recoveredAt) {
				e.recoveredAt = at
			}
		}
	}
	if key.Model == "" {
		if e := b.Entries[key]; e != nil {
			recoverEntry(key, e, true)
		}
	} else {
		for k, e := range b.Entries {
			if k.Purpose == key.Purpose && k.Provider == key.Provider && k.Model != "" && launcherModelMatches(k.Model, key.Model) {
				recoverEntry(k, e, k == key)
			}
		}
	}
	if !newerFailure {
		b.noteProviderRecoveredLocked(key.Provider, key.Model, at)
	}
	b.Mu.Unlock()
	if logf != nil {
		for _, k := range recoveredKeys {
			logf("purpose_health recovered purpose=%q provider=%q model=%q", k.Purpose, k.Provider, k.Model)
		}
	}
	return len(recoveredKeys) > 0
}

// RecordObservedProviderSuccess closes any open or half-open launcher-purpose cooldown entries matching
// (provider, model) whose recorded failure predates at. Direct-API circuit entries are never modified,
// and empty-model entries stay strictly isolated from explicit-model entries.
func (b *PurposeHealthBook) RecordObservedProviderSuccess(provider, model string, at time.Time, logf func(string, ...any)) int {
	if b == nil || provider == "" {
		return 0
	}
	var recoveredKeys []PurposeHealthKey
	b.Mu.Lock()
	now := b.clock()
	if at.IsZero() {
		at = now
	} else {
		at = at.UTC()
	}
	newerFailure := false
	for k, e := range b.Entries {
		if isAPIPurposeID(k.Purpose) || k.Provider != provider {
			continue
		}
		if !launcherModelMatches(k.Model, model) {
			continue
		}
		if !e.lastFailedAt.IsZero() && e.lastFailedAt.After(at) {
			newerFailure = true
			continue
		}
		wasOpen := e.State != assistantwire.PurposeCircuitClosed || e.Probing
		if wasOpen || e.observedStreak > 0 || e.observedRateHits > 0 {
			e.totalCalls++
			e.lastUsedAt = now
			e.resetRecovered(at)
			if wasOpen {
				recoveredKeys = append(recoveredKeys, k)
			}
		}
	}
	if !newerFailure {
		b.noteProviderRecoveredLocked(provider, model, at)
	}
	b.Mu.Unlock()
	if logf != nil {
		for _, k := range recoveredKeys {
			logf("purpose_health recovered purpose=%q provider=%q model=%q", k.Purpose, k.Provider, k.Model)
		}
	}
	return len(recoveredKeys)
}

// AcquireLauncher decides whether a launcher purpose candidate should run directly (purposeRoutePrimary),
// run as the single bounded half-open recovery probe (PurposeRouteProbe), or fail over to a backup
// (purposeRouteFallback). When model is empty (launcher default), it falls back to any active tripped
// entry for (purpose, provider) whose model is not claimed explicitly by excludedModels.
func (b *PurposeHealthBook) AcquireLauncher(purpose, provider, model string, excludedModels []string) (decision int, probeToken uint64, resolvedKey PurposeHealthKey, recoveredAt, openUntil, lastFailedAt time.Time) {
	return b.acquireLauncher(purpose, provider, model, excludedModels, true)
}

// PeekLauncher evaluates AcquireLauncher without mutating circuit or half-open probe state.
func (b *PurposeHealthBook) PeekLauncher(purpose, provider, model string, excludedModels []string) (decision int, resolvedKey PurposeHealthKey, recoveredAt, openUntil, lastFailedAt time.Time) {
	decision, _, resolvedKey, recoveredAt, openUntil, lastFailedAt = b.acquireLauncher(purpose, provider, model, excludedModels, false)
	return decision, resolvedKey, recoveredAt, openUntil, lastFailedAt
}

func (b *PurposeHealthBook) acquireLauncher(purpose, provider, model string, excludedModels []string, claimProbe bool) (decision int, probeToken uint64, resolvedKey PurposeHealthKey, recoveredAt, openUntil, lastFailedAt time.Time) {
	exact := PurposeHealthKey{Purpose: purpose, Provider: provider, Model: model}
	if b == nil || purpose == "" || provider == "" {
		return purposeRoutePrimary, 0, exact, time.Time{}, time.Time{}, time.Time{}
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	now := b.clock()
	resolvedKey = exact
	e := b.Entries[exact]
	if model == "" && (e == nil || e.State == assistantwire.PurposeCircuitClosed) {
		var bestKey PurposeHealthKey
		var best *PurposeHealthEntry
		for k, cand := range b.Entries {
			if k.Purpose != purpose || k.Provider != provider || k.Model == "" || cand.State == assistantwire.PurposeCircuitClosed {
				continue
			}
			if slices.ContainsFunc(excludedModels, func(m string) bool { return m != "" && launcherModelMatches(m, k.Model) }) {
				continue
			}
			if best == nil || cand.lastFailedAt.After(best.lastFailedAt) ||
				(cand.lastFailedAt.Equal(best.lastFailedAt) && purposeHealthKeyLess(k, bestKey)) {
				bestKey, best = k, cand
			}
		}
		if best != nil {
			resolvedKey, e = bestKey, best
		}
	}
	if e == nil {
		return purposeRoutePrimary, 0, resolvedKey, time.Time{}, time.Time{}, time.Time{}
	}
	if claimProbe {
		e.lastUsedAt = now
	}
	recoveredAt, openUntil, lastFailedAt = e.recoveredAt, e.OpenUntil, e.lastFailedAt
	switch e.State {
	case assistantwire.PurposeCircuitClosed:
		return purposeRoutePrimary, 0, resolvedKey, recoveredAt, time.Time{}, lastFailedAt
	case assistantwire.PurposeCircuitOpen:
		if !now.Before(e.OpenUntil) {
			if !claimProbe {
				return PurposeRouteProbe, 0, resolvedKey, recoveredAt, e.OpenUntil, lastFailedAt
			}
			e.State = assistantwire.PurposeCircuitHalfOpen
			e.Probing = true
			e.probeStartedAt = now
			e.probeSeq++
			return PurposeRouteProbe, e.probeSeq, resolvedKey, recoveredAt, e.OpenUntil, lastFailedAt
		}
		return purposeRouteFallback, 0, resolvedKey, recoveredAt, e.OpenUntil, lastFailedAt
	case assistantwire.PurposeCircuitHalfOpen:
		probeLimit := b.probeDurationFor(e)
		if !e.Probing || (!e.probeStartedAt.IsZero() && now.Sub(e.probeStartedAt) >= probeLimit) {
			if !claimProbe {
				return PurposeRouteProbe, 0, resolvedKey, recoveredAt, e.OpenUntil, lastFailedAt
			}
			e.Probing = true
			e.probeStartedAt = now
			e.probeSeq++
			return PurposeRouteProbe, e.probeSeq, resolvedKey, recoveredAt, e.OpenUntil, lastFailedAt
		}
		probeEnd := e.probeStartedAt.Add(probeLimit)
		if probeEnd.After(openUntil) {
			openUntil = probeEnd
		}
		return purposeRouteFallback, 0, resolvedKey, recoveredAt, openUntil, lastFailedAt
	default:
		return purposeRoutePrimary, 0, resolvedKey, recoveredAt, time.Time{}, lastFailedAt
	}
}

// NoteFallbackRouted records that a tripped or held primary routed a call to a healthy configured fallback.
func (b *PurposeHealthBook) NoteFallbackRouted(primary PurposeHealthKey, fallbackLabel string, logf func(string, ...any)) {
	var (
		shouldLog bool
		alert     *assistantwire.PurposeHealthAlert
		hook      func(assistantwire.PurposeHealthAlert)
	)
	b.Mu.Lock()
	now := b.clock()
	var e *PurposeHealthEntry
	if primary.Purpose != "" && primary.Provider != "" {
		e = b.entryLocked(primary, now)
	}
	if e != nil {
		e.lastUsedAt = now
		e.fallbackRoutes++
		if e.activeFallback != fallbackLabel {
			e.activeFallback = fallbackLabel
			e.fallbackLogged = false
		}
		if !e.fallbackLogged {
			e.fallbackLogged = true
			shouldLog = true
		}
		if e.State != assistantwire.PurposeCircuitClosed {
			if e.observedCooldown {
				alert, hook = b.emitAlertLocked(primary, e, now)
			} else if n := len(b.alerts); n > 0 {
				last := &b.alerts[n-1]
				if last.Purpose == primary.Purpose && last.Provider == primary.Provider && last.Model == primary.Model && last.Fallback == "" {
					last.Fallback = fallbackLabel
				}
			}
		}
	}
	b.Mu.Unlock()
	if shouldLog && logf != nil {
		logf("purpose_health fallback purpose=%q primary=%q model=%q fallback=%q", primary.Purpose, primary.Provider, primary.Model, fallbackLabel)
	}
	if alert != nil {
		if logf != nil {
			logf("purpose_health alert purpose=%q provider=%q model=%q state=%s failures=%d/%d rate=%.1f%% fallback=%q suppressed=%d error=%q",
				alert.Purpose, alert.Provider, alert.Model, alert.State, alert.WindowFailures, alert.WindowCalls,
				alert.FailureRate*100, alert.Fallback, alert.Suppressed, alert.LastFailure)
		}
		if hook != nil {
			hook(*alert)
		}
	}
}

// IsTripped reports whether key's circuit is currently open or half-open.
func (b *PurposeHealthBook) IsTripped(key PurposeHealthKey) bool {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	e := b.Entries[key]
	return e != nil && (e.State == assistantwire.PurposeCircuitOpen || e.State == assistantwire.PurposeCircuitHalfOpen)
}

func (b *PurposeHealthBook) hasProviderModelCooling(provider, model string) bool {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	now := b.clock()
	for k, e := range b.Entries {
		if k.Provider != provider {
			continue
		}
		if model != "" && k.Model != "" && !launcherModelMatches(k.Model, model) {
			continue
		}
		switch e.State {
		case assistantwire.PurposeCircuitOpen:
			if now.Before(e.OpenUntil) {
				return true
			}
		case assistantwire.PurposeCircuitHalfOpen:
			if e.Probing && !e.probeStartedAt.IsZero() && now.Sub(e.probeStartedAt) < b.probeDurationFor(e) {
				return true
			}
		}
	}
	return false
}

// PurposeHealthSnapshots are every API purpose's circuit as it stands (the self-check reads them).
func (c *Component) PurposeHealthSnapshots() []assistantwire.PurposeModelHealth {
	return c.purposeHealth.Snapshots("")
}

func (b *PurposeHealthBook) Snapshots(purposeFilter string) []assistantwire.PurposeModelHealth {
	b.Mu.Lock()
	out := make([]assistantwire.PurposeModelHealth, 0, len(b.Entries))
	for k, e := range b.Entries {
		if purposeFilter != "" && k.Purpose != purposeFilter && ModelCategoryID(k.Purpose) != purposeFilter {
			continue
		}
		out = append(out, e.snapshot(k))
	}
	b.Mu.Unlock()
	slices.SortFunc(out, func(a, b assistantwire.PurposeModelHealth) int {
		return cmp.Or(strings.Compare(a.Purpose, b.Purpose), strings.Compare(a.Provider, b.Provider), strings.Compare(a.Model, b.Model))
	})
	return out
}

func (b *PurposeHealthBook) RecentAlerts(purposeFilter string) []assistantwire.PurposeHealthAlert {
	b.Mu.Lock()
	out := make([]assistantwire.PurposeHealthAlert, 0, len(b.alerts))
	for i := len(b.alerts) - 1; i >= 0; i-- {
		a := b.alerts[i]
		if purposeFilter != "" && a.Purpose != purposeFilter && ModelCategoryID(a.Purpose) != purposeFilter {
			continue
		}
		out = append(out, a)
	}
	b.Mu.Unlock()
	return out
}

// PurposeSnapshot returns the active tripped circuit for purpose (or any child purpose under its category running on
// the same provider/model), or an exact matching snapshot when non-empty.
func (b *PurposeHealthBook) PurposeSnapshot(purpose, provider, model string) *assistantwire.PurposeModelHealth {
	b.Mu.Lock()
	defer b.Mu.Unlock()
	exact := PurposeHealthKey{Purpose: purpose, Provider: provider, Model: model}
	if e := b.Entries[exact]; e != nil && e.State != assistantwire.PurposeCircuitClosed {
		snap := e.snapshot(exact)
		return &snap
	}
	var worst *assistantwire.PurposeModelHealth
	for k, e := range b.Entries {
		if e.State == assistantwire.PurposeCircuitClosed {
			continue
		}
		if k.Purpose != purpose && ModelCategoryID(k.Purpose) != purpose {
			continue
		}
		if provider != "" && k.Provider != provider {
			continue
		}
		if model != "" && k.Model != model {
			continue
		}
		snap := e.snapshot(k)
		if worst == nil || snap.FailureRate > worst.FailureRate || (snap.FailureRate == worst.FailureRate && snap.Purpose < worst.Purpose) {
			copySnap := snap
			worst = &copySnap
		}
	}
	if worst != nil {
		return worst
	}
	if e := b.Entries[exact]; e != nil && (e.totalCalls > 0 || e.fallbackRoutes > 0) {
		snap := e.snapshot(exact)
		return &snap
	}
	return nil
}

// LauncherPurposeSnapshot returns the latest recorded health snapshot for a launcher purpose.
// When model is non-empty, it delegates to PurposeSnapshot; when model is empty (launcher default),
// it scans all matching (purpose, provider) entries (including empty-model entries) excluding any
// explicit backup models listed in excludedModels, preferring non-closed circuits and then the most
// recently failed entry.
func (b *PurposeHealthBook) LauncherPurposeSnapshot(purpose, provider, model string, excludedModels ...string) *assistantwire.PurposeModelHealth {
	if b == nil || purpose == "" || provider == "" {
		return nil
	}
	if model != "" {
		return b.PurposeSnapshot(purpose, provider, model)
	}
	b.Mu.Lock()
	defer b.Mu.Unlock()
	var bestKey PurposeHealthKey
	var best *PurposeHealthEntry
	for k, e := range b.Entries {
		if k.Purpose != purpose || k.Provider != provider || (e.totalCalls == 0 && e.fallbackRoutes == 0) {
			continue
		}
		if k.Model != "" && slices.ContainsFunc(excludedModels, func(m string) bool { return m != "" && launcherModelMatches(m, k.Model) }) {
			continue
		}
		if best == nil {
			bestKey, best = k, e
			continue
		}
		curOpen := e.State != assistantwire.PurposeCircuitClosed
		bestOpen := best.State != assistantwire.PurposeCircuitClosed
		if curOpen != bestOpen {
			if curOpen {
				bestKey, best = k, e
			}
			continue
		}
		if e.lastFailedAt.After(best.lastFailedAt) ||
			(e.lastFailedAt.Equal(best.lastFailedAt) && (e.lastUsedAt.After(best.lastUsedAt) ||
				(e.lastUsedAt.Equal(best.lastUsedAt) && purposeHealthKeyLess(k, bestKey)))) {
			bestKey, best = k, e
		}
	}
	if best == nil {
		return nil
	}
	snap := best.snapshot(bestKey)
	return &snap
}

// ---- configured fallback resolution ----

// purposeFallbacks reads the stored assistant.purpose_fallbacks setting (map of purpose/category/"*" → fallback bindings).
func (c *Component) purposeFallbacks(ctx context.Context) map[string][]assistantwire.PurposeFallbackBinding {
	out := map[string][]assistantwire.PurposeFallbackBinding{}
	if st := c.host.Store(); st != nil {
		var saved map[string][]assistantwire.PurposeFallbackBinding
		if _, err := MemoSetting(ctx, st, PurposeFallbacksKey, &saved); err != nil {
			c.host.Logf("purpose_health: read %s: %v", PurposeFallbacksKey, err)
			return out
		}
		for k, list := range saved {
			if len(list) > 0 {
				out[k] = slices.Clone(list)
			}
		}
	}
	return out
}

func toModelBindings(list []assistantwire.PurposeFallbackBinding) []assistantwire.ModelBinding {
	out := make([]assistantwire.ModelBinding, len(list))
	for i, item := range list {
		out[i] = assistantwire.ModelBinding{Provider: item.Provider, Model: item.Model, Effort: item.Effort}
	}
	return out
}

func (c *Component) viaMachineUnavailable(ctx context.Context, viaMachine string) bool {
	if viaMachine == "" {
		return false
	}
	d, ok := c.host.Device(ctx, viaMachine)
	return !ok || !d.Online
}

var ErrPurposeCircuitOpen = errors.New("purpose circuit breaker is open")

// ErrTerminalModelCooldown means the (provider, model) pair was recently proven to reject this account/key with a
// deterministic model-unavailable answer and is in its terminal-failure cooldown, so the call was not sent. It wraps
// ai.ErrModelUnavailable so callers classify it as a model problem, while errors.Is(err, ErrTerminalModelCooldown)
// identifies the skip for background loops.
var ErrTerminalModelCooldown = errors.New("model is in terminal-failure cooldown")

// terminalCooldownError pairs the skip sentinel with the typed model-unavailable kind. It deliberately does not wrap
// ai.PausedError: a cooldown skip is a terminal model fact, not a connection hold, and coding it as model_paused
// would mislabel it to extension callers (ModelCallError prefers the paused branch). Background loops that only know
// a failed model call take their established failure backoff (inbox triage's failed -> rule tier + ruled exponential
// retry); loops that must preserve a per-conversation streak branch on IsTerminalModelCooldown in their own component
// (infotag). The call was never sent, so the ai connection gate is untouched.
type terminalCooldownError struct {
	until time.Time
}

func (e *terminalCooldownError) Error() string {
	return fmt.Sprintf("%s until %s", ErrTerminalModelCooldown.Error(), e.until.Format(time.RFC3339))
}

// Unwrap exposes both the skip sentinel (for cooldown branching) and the typed model-unavailable kind
// (for user-facing/outage classification). Go walks []error via errors.Is/As.
func (e *terminalCooldownError) Unwrap() []error {
	return []error{ErrTerminalModelCooldown, ai.ModelUnavailableError()}
}

// TerminalCooldownError reports the active cooldown error for a key, nil when not cooling down. A half-open probe
// still in flight counts as cooling down too: concurrent resolves must fail/fallback instead of sending a second
// request to the unproven pair (the single admitted probe is the only request allowed).
func (b *terminalCooldownBook) CooldownError(key terminalCooldownKey) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil || (b.disabled && !e.canaryOnly) {
		return nil
	}
	now := b.clock()
	switch e.state {
	case assistantwire.PurposeCircuitOpen:
		if now.Before(e.openUntil) {
			return &terminalCooldownError{until: e.openUntil}
		}
	case assistantwire.PurposeCircuitHalfOpen:
		if !e.probing {
			return nil
		}
		probeEnd := e.probeStarted.Add(b.probeLimit())
		if !e.probeStarted.IsZero() && !now.Before(probeEnd) {
			return nil // the probe lease expired; the next Acquire admits a fresh probe
		}
		until := e.openUntil
		if probeEnd.After(now) {
			until = probeEnd
		}
		return &terminalCooldownError{until: until}
	}
	return nil
}

// IsTerminalModelCooldown reports whether err is a terminal-cooldown skip (not the upstream 400 itself).
func IsTerminalModelCooldown(err error) bool {
	return errors.Is(err, ErrTerminalModelCooldown)
}

// ResolvePurposeClient resolves purpose id's API client, applying sliding-window error-rate circuit breaking and
// configured healthy direct-API fallback routing.
func (c *Component) ResolvePurposeClient(ctx context.Context, id, operation string) (*ai.Client, ai.Config, error) {
	return c.resolvePurposeClientMode(ctx, id, operation, false, false, false)
}

func (c *Component) resolvePurposeClientForImages(ctx context.Context, id, operation string) (*ai.Client, ai.Config, error) {
	return c.resolvePurposeClientMode(ctx, id, operation, false, false, true)
}

// ResolveDirectPurposeClient resolves a strictly direct-API client for purpose id (never CLI model.run) from a
// single model/config snapshot. Unconfigured or launcher-backed bindings return (nil, zero, nil) BEFORE acquiring
// any circuit-breaker half-open probe, avoiding TOCTOU races and leaked probes.
func (c *Component) ResolveDirectPurposeClient(ctx context.Context, id, operation string) (*ai.Client, ai.Config, error) {
	return c.resolvePurposeClientMode(ctx, id, operation, true, false, false)
}

// ResolveDirectPurposeClientFailFast behaves like resolveDirectPurposeClient, except when the primary circuit is open
// and no healthy configured fallback is available it fails fast with errPurposeCircuitOpen instead of passing through.
func (c *Component) ResolveDirectPurposeClientFailFast(ctx context.Context, id, operation string) (*ai.Client, ai.Config, error) {
	return c.resolvePurposeClientMode(ctx, id, operation, true, true, false)
}

func (s *Component) resolvePurposeClientMode(ctx context.Context, id, operation string, directOnly, failFastOnOpen, requireImages bool) (*ai.Client, ai.Config, error) {
	if s.PurposeDisabled(ctx, id) {
		// Switched off by the owner (triage_operations.go): nothing is sent, counted or fed to the circuit.
		return nil, ai.Config{}, purposeDisabledError{}
	}
	b, record, err := s.resolveModelRecord(ctx, id, nil)
	if err != nil {
		return nil, ai.Config{}, err
	}
	if !isExtensionPurpose(id) && record.Candidates != nil && record.Candidates.Mode == CandidatesCustom && len(record.Candidates.Custom) > 0 {
		return s.resolvePurposeCandidateClient(ctx, id, operation, b, record.Candidates.Custom, directOnly, failFastOnOpen, requireImages)
	}
	if name, ok := strings.CutPrefix(b.Provider, "launcher."); ok {
		stored := s.StoredLaunchers(ctx)
		if slices.ContainsFunc(stored, func(l StoredLauncher) bool { return l.Name == name && l.Kind == proto.KindFallback }) {
			return s.resolveFallbackProviderClient(ctx, id, operation, b, stored, name, directOnly, failFastOnOpen, requireImages)
		}
	}
	c, err := s.ApiConfig(ctx, b)
	if err != nil {
		return nil, ai.Config{}, err
	}
	if directOnly && (!c.Configured() || c.RunLauncher != "") {
		return nil, ai.Config{}, nil
	}
	primaryModel := cmp.Or(c.Model, b.Model)
	primaryKey := PurposeHealthKey{Purpose: id, Provider: b.Provider, Model: primaryModel}
	terminalKey := terminalCooldownKey{Provider: b.Provider, Model: primaryModel}
	if !c.Configured() {
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, false, 0, false, false, 0), c, nil
	}
	if requireImages {
		if imgErr := s.checkModelImageSupport(ctx, b.Provider, c, true); imgErr != nil {
			return nil, c, imgErr
		}
	}
	// Resolve the configurable terminal cooldown term once per resolution (cached briefly).
	s.terminalCooldownDuration(ctx)
	// The terminal (provider, model) cooldown is a deterministic fact and takes precedence over the error-rate
	// circuit: it opens on the first "model not supported" answer and blocks every purpose sharing the pair.
	termDecision, termToken := s.terminalCooldown.Acquire(terminalKey)
	if termDecision == PurposeRouteProbe {
		// One half-open probe may run on the primary. A local hold/offline machine cannot probe: defer it until the
		// hold ends (or a fresh term) and fall through to fallback/fail-fast instead of burning the recovery lease.
		if pause := ai.HeldActive(c); pause != nil {
			s.terminalCooldown.DeferProbeUntil(terminalKey, termToken, pause.Until)
			termDecision = purposeRouteFallback
		} else if s.viaMachineUnavailable(ctx, c.ViaMachine) {
			s.terminalCooldown.DeferProbeUntil(terminalKey, termToken, time.Time{})
			termDecision = purposeRouteFallback
		}
	}
	if termDecision == PurposeRouteProbe {
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, false, 0, false, true, termToken), c, nil
	}
	if termDecision == purposeRouteFallback {
		if fbProvider, fbCfg, fbProbe, fbToken, ok := s.resolveHealthyPurposeFallback(ctx, id, b, c, requireImages); ok {
			fbModel := cmp.Or(fbCfg.Model, "")
			fbLabel := fbProvider
			if fbModel != "" {
				fbLabel += "/" + fbModel
			}
			s.purposeHealth.NoteFallbackRouted(primaryKey, fbLabel, s.host.Logf)
			fbKey := PurposeHealthKey{Purpose: id, Provider: fbProvider, Model: fbModel}
			return s.countedClientWithHealth(id, operation, fbProvider, fbCfg, fbKey, fbProbe, fbToken, false, false, 0), fbCfg, nil
		}
		// Cooling down with no usable fallback: never send another certain-400 request. Background loops skip the
		// round on this typed error; interactive callers get the model-unavailable cause immediately.
		if cdErr := s.terminalCooldown.CooldownError(terminalKey); cdErr != nil {
			return nil, ai.Config{}, cdErr
		}
	}
	// One of Sorting's operations on Sorting's own provider and model goes by Sorting's circuit first (triage_circuit.go).
	sorting, through, sharesSorting := s.acquireSorting(ctx, id, b, c, primaryKey)
	decision, probeToken := purposeRouteFallback, uint64(0)
	if through {
		decision, probeToken = s.purposeHealth.Acquire(primaryKey)
	}
	if decision == PurposeRouteProbe {
		if pause := ai.HeldActive(c); pause != nil {
			s.purposeHealth.deferProbeUntil(primaryKey, probeToken, pause.Until)
			decision, probeToken = purposeRouteFallback, 0
		} else if s.viaMachineUnavailable(ctx, c.ViaMachine) {
			s.purposeHealth.deferProbeUntil(primaryKey, probeToken, time.Time{})
			decision, probeToken = purposeRouteFallback, 0
		}
	}
	var shared []sharedCircuit // the circuits the call counts in besides its own: Sorting's, while it reaches the primary
	routed := primaryKey       // the circuit that sent the call to the fallbacks
	switch {
	case !sharesSorting:
	case !through:
		routed = sorting.key
	case decision == purposeRouteFallback: // its own circuit keeps the operation off the primary: Sorting's probe waits
		s.purposeHealth.releaseShared([]sharedCircuit{sorting})
	default:
		shared = []sharedCircuit{sorting}
	}
	switch decision {
	case PurposeRouteProbe:
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, true, probeToken, false, false, 0, shared...), c, nil
	case purposeRouteFallback:
		if fbProvider, fbCfg, fbProbe, fbToken, ok := s.resolveHealthyPurposeFallback(ctx, id, b, c, requireImages); ok {
			fbModel := cmp.Or(fbCfg.Model, "")
			fbLabel := fbProvider
			if fbModel != "" {
				fbLabel += "/" + fbModel
			}
			s.purposeHealth.NoteFallbackRouted(routed, fbLabel, s.host.Logf)
			fbKey := PurposeHealthKey{Purpose: id, Provider: fbProvider, Model: fbModel}
			return s.countedClientWithHealth(id, operation, fbProvider, fbCfg, fbKey, fbProbe, fbToken, false, false, 0), fbCfg, nil
		}
		// No healthy configured fallback: clear stale active fallback label and either fail fast (interactive callers)
		// or pass through without spawning CLI model.run.
		s.purposeHealth.clearActiveFallback(routed)
		if failFastOnOpen {
			return nil, ai.Config{}, ErrPurposeCircuitOpen
		}
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, false, 0, true, false, 0), c, nil
	default:
		// While the primary connection is actively held (e.g. HTTP 429 quota pause or 503 busy backoff), paused calls
		// are not sent and do not trip the error-rate circuit. Route straight to a healthy configured fallback until
		// the hold expires, then let normal traffic probe the primary to clear the gate.
		if pause := ai.HeldActive(c); pause != nil {
			if fbProvider, fbCfg, fbProbe, fbToken, ok := s.resolveHealthyPurposeFallback(ctx, id, b, c, requireImages); ok {
				s.purposeHealth.releaseShared(shared)
				fbModel := cmp.Or(fbCfg.Model, "")
				fbLabel := fbProvider
				if fbModel != "" {
					fbLabel += "/" + fbModel
				}
				s.purposeHealth.NoteFallbackRouted(routed, fbLabel, s.host.Logf)
				fbKey := PurposeHealthKey{Purpose: id, Provider: fbProvider, Model: fbModel}
				return s.countedClientWithHealth(id, operation, fbProvider, fbCfg, fbKey, fbProbe, fbToken, false, false, 0), fbCfg, nil
			}
		}
		s.purposeHealth.clearActiveFallback(routed)
		return s.countedClientWithHealth(id, operation, b.Provider, c, primaryKey, false, 0, false, false, 0, shared...), c, nil
	}
}

// resolveHealthyPurposeFallback picks the first explicitly configured, direct-API, healthy (or half-open probe-eligible)
// fallback binding for purpose. Policy invariant: never silently falls back to CLI model.run (RunLauncher != "") or
// unconfigured providers.
func (c *Component) resolveHealthyPurposeFallback(ctx context.Context, purpose string, primary assistantwire.ModelBinding, primaryCfg ai.Config, requireImages bool) (string, ai.Config, bool, uint64, bool) {
	var candidates []assistantwire.ModelBinding
	fallbacks := c.purposeFallbacks(ctx)
	candidates = append(candidates, toModelBindings(fallbacks[purpose])...)
	if cat := ModelCategoryID(purpose); cat != "" && cat != purpose {
		candidates = append(candidates, toModelBindings(fallbacks[cat])...)
	}
	candidates = append(candidates, toModelBindings(fallbacks["*"])...)

	if isExtensionPurpose(purpose) {
		if setting := c.candidateSettingOf(ctx, purpose); setting != nil && setting.Mode == CandidatesCustom {
			candidates = append(candidates, setting.Custom...)
		}
	}

	settings := c.host.Settings(ctx)
	for _, name := range CleanLimitFallbacks(settings.limitFallbacks) {
		candidates = append(candidates, assistantwire.ModelBinding{Provider: LauncherProvider(name)})
	}
	if primaryName, ok := strings.CutPrefix(primary.Provider, "launcher."); ok && primaryName != "" {
		if rec, exists := c.host.Hello(ctx).Models.LauncherRecovery[settings.machineID]; exists {
			for _, name := range rec.Fallbacks[primaryName] {
				if name = strings.TrimSpace(name); name != "" {
					candidates = append(candidates, assistantwire.ModelBinding{Provider: LauncherProvider(name)})
				}
			}
		}
	}

	if len(candidates) == 0 {
		return "", ai.Config{}, false, 0, false
	}

	hidden := c.HiddenLaunchers(ctx)
	stored := c.StoredLaunchers(ctx)
	candidates = fallback.ExpandBindings(managedLaunchersOf(stored), candidates)
	primaryModel := cmp.Or(primaryCfg.Model, primary.Model)
	seen := map[PurposeHealthKey]bool{}

	for _, cand := range candidates {
		cand.Provider = strings.TrimSpace(cand.Provider)
		cand.Model = strings.TrimSpace(cand.Model)
		if cand.Provider == "" {
			continue
		}
		launcherName, isLauncher := strings.CutPrefix(cand.Provider, "launcher.")
		if isLauncher && (proto.IsExternalLauncher(launcherName) || slices.Contains(hidden, launcherName)) {
			continue
		}
		if _, unlisted := unlistedFallbackTarget(stored, proto.FallbackTarget{Provider: cand.Provider, Model: cand.Model}, ""); unlisted {
			continue
		}
		cfg, err := c.ApiConfig(ctx, cand)
		if err != nil {
			continue
		}
		// Never silently fall back to CLI model.run or burn local CLI quota; skip text-only fallbacks for image calls.
		if cfg.RunLauncher != "" || !cfg.Configured() || (requireImages && cfg.ModelNoImageInput) {
			continue
		}
		model := cmp.Or(cfg.Model, cand.Model)
		if cand.Provider == primary.Provider && model == primaryModel {
			continue
		}
		key := PurposeHealthKey{Purpose: purpose, Provider: cand.Provider, Model: model}
		if seen[key] {
			continue
		}
		seen[key] = true
		// A candidate pair with a proven terminal model-unavailable answer is skipped while its cooldown runs.
		if c.terminalCooldown.CoolingDown(terminalCooldownKey{Provider: cand.Provider, Model: model}) {
			continue
		}
		if c.viaMachineUnavailable(ctx, cfg.ViaMachine) {
			continue
		}
		if isLauncher && launcherName != "" {
			machine := cmp.Or(cfg.ViaMachine, settings.machineID)
			if machine != "" {
				if h, found := c.LauncherHealth(ctx, machine, launcherName); found && h.Unusable() {
					continue
				}
			}
		}
		if ai.HeldActive(cfg) != nil {
			continue
		}
		usable, isProbe, probeToken := c.purposeHealth.AcquireFallback(key)
		if !usable {
			continue
		}
		return cand.Provider, cfg, isProbe, probeToken, true
	}
	return "", ai.Config{}, false, 0, false
}

func (s *Component) purposeFallbackBindings(ctx context.Context, id string) []assistantwire.ModelBinding {
	pf := s.purposeFallbacks(ctx)
	var out []assistantwire.ModelBinding
	for _, key := range []string{id, ModelCategoryID(id), "*"} {
		out = append(out, toModelBindings(pf[key])...)
	}
	return out
}

// fallbackChainTarget keeps the configured binding that produced a concrete target. Sorting's shared-circuit check
// needs that pre-expansion identity, while independent custom and purpose fallbacks keep their own binding.
type fallbackChainTarget struct {
	target proto.FallbackTarget
	source assistantwire.ModelBinding
}

func expandFallbackChainTargets(stored []StoredLauncher, bindings []assistantwire.ModelBinding) []fallbackChainTarget {
	providers := managedLaunchersOf(stored)
	var out []fallbackChainTarget
	for _, source := range bindings {
		targets := fallback.ExpandWithExtras(providers, "", "", "", []assistantwire.ModelBinding{source})
		for _, target := range targets {
			out = append(out, fallbackChainTarget{target: target, source: source})
		}
	}
	return out
}

func (s *Component) resolveFallbackProviderClient(ctx context.Context, id, operation string, b assistantwire.ModelBinding, stored []StoredLauncher, name string, directOnly, failFastOnOpen, requireImages bool) (*ai.Client, ai.Config, error) {
	bindings := append([]assistantwire.ModelBinding{b}, s.purposeFallbackBindings(ctx, id)...)
	rawTargets := expandFallbackChainTargets(stored, bindings)
	primaryKey := PurposeHealthKey{Purpose: id, Provider: b.Provider, Model: cmp.Or(b.Model, name)}
	return s.resolveFallbackChainClient(ctx, id, operation, name, primaryKey, rawTargets, stored, b.Model, directOnly, failFastOnOpen, requireImages)
}

// resolvePurposeCandidateClient puts the evaluated binding first and its custom fallbacks after it. Shared purposes
// inherit the owner record through resolveModelRecord; the separately configured purpose fallbacks remain last.
func (s *Component) resolvePurposeCandidateClient(ctx context.Context, id, operation string, primary assistantwire.ModelBinding, custom []assistantwire.ModelBinding, directOnly, failFastOnOpen, requireImages bool) (*ai.Client, ai.Config, error) {
	stored := s.StoredLaunchers(ctx)
	bindings := append([]assistantwire.ModelBinding{primary}, custom...)
	bindings = append(bindings, s.purposeFallbackBindings(ctx, id)...)
	rawTargets := expandFallbackChainTargets(stored, bindings)
	primaryKey := PurposeHealthKey{Purpose: id, Provider: primary.Provider, Model: primary.Model}
	return s.resolveFallbackChainClient(ctx, id, operation, ModelRecordKey(id), primaryKey, rawTargets, stored, primary.Model, directOnly, failFastOnOpen, requireImages)
}

func (s *Component) resolveFallbackChainClient(ctx context.Context, id, operation, name string, primaryKey PurposeHealthKey, rawTargets []fallbackChainTarget, stored []StoredLauncher, forcedModel string, directOnly, failFastOnOpen, requireImages bool) (*ai.Client, ai.Config, error) {
	hidden := s.HiddenLaunchers(ctx)
	type resolvedTarget struct {
		target proto.FallbackTarget
		source assistantwire.ModelBinding
		cfg    ai.Config
	}
	seen := map[PurposeHealthKey]bool{}
	var ready []resolvedTarget
	for _, raw := range rawTargets {
		t := raw.target
		if t.Provider == "" {
			continue
		}
		if _, unlisted := unlistedFallbackTarget(stored, t, forcedModel); unlisted {
			continue
		}
		if ln, ok := strings.CutPrefix(t.Provider, "launcher."); ok && (proto.IsExternalLauncher(ln) || slices.Contains(hidden, ln)) {
			continue
		}
		cfg, err := s.ApiConfig(ctx, assistantwire.ModelBinding{Provider: t.Provider, Model: t.Model, Effort: t.Effort})
		if err != nil || cfg.RunLauncher != "" || !cfg.Configured() || (requireImages && cfg.ModelNoImageInput) {
			continue
		}
		model := cmp.Or(cfg.Model, t.Model)
		k := PurposeHealthKey{Purpose: id, Provider: t.Provider, Model: model}
		if seen[k] {
			continue
		}
		seen[k] = true
		t.Model = model
		ready = append(ready, resolvedTarget{target: t, source: raw.source, cfg: cfg})
	}
	if len(ready) == 0 {
		if directOnly {
			return nil, ai.Config{}, nil
		}
		return nil, ai.Config{}, i18n.Err("assistant-models_launchers.err_fallback_no_target", i18n.Args{"name": name})
	}
	s.terminalCooldownDuration(ctx)
	targets := make([]proto.FallbackTarget, len(ready))
	for i, rt := range ready {
		targets[i] = rt.target
	}
	firstCfg := ready[0].cfg
	anyEligible := false
	for _, rt := range ready {
		key := PurposeHealthKey{Purpose: id, Provider: rt.target.Provider, Model: rt.target.Model}
		if s.viaMachineUnavailable(ctx, rt.cfg.ViaMachine) ||
			ai.HeldActive(rt.cfg) != nil ||
			s.terminalCooldown.CoolingDown(terminalCooldownKey{Provider: rt.target.Provider, Model: rt.target.Model}) ||
			s.purposeHealth.isCoolingDown(key) {
			continue
		}
		if sortingKey, shares := s.sortingCircuitKey(ctx, id, rt.source, key); shares && s.purposeHealth.isCoolingDown(sortingKey) {
			continue
		}
		firstCfg = rt.cfg
		anyEligible = true
		break
	}
	if failFastOnOpen && !anyEligible {
		return nil, ai.Config{}, ErrPurposeCircuitOpen
	}
	if primaryKey.Model == "" {
		for _, rt := range ready {
			if rt.target.Provider == primaryKey.Provider {
				primaryKey.Model = rt.target.Model
				break
			}
		}
	}
	client := ai.NewDelegate(firstCfg, func(callCtx context.Context, req ai.Request) (ai.Reply, error) {
		return fallback.RunChain(callCtx, req, targets, func(callCtx context.Context, idx int, target proto.FallbackTarget, callReq ai.Request) (ai.Reply, error) {
			cfg := ready[idx].cfg
			if s.viaMachineUnavailable(callCtx, cfg.ViaMachine) {
				return ai.Reply{}, fallback.WrapSkip(fmt.Errorf("machine %s is offline", cfg.ViaMachine))
			}
			key := PurposeHealthKey{Purpose: id, Provider: target.Provider, Model: target.Model}
			termKey := terminalCooldownKey{Provider: target.Provider, Model: target.Model}
			termDecision, termToken := s.terminalCooldown.Acquire(termKey)
			termProbe := false
			if termDecision == PurposeRouteProbe {
				if pause := ai.HeldActive(cfg); pause != nil {
					s.terminalCooldown.DeferProbeUntil(termKey, termToken, pause.Until)
					return ai.Reply{}, fallback.WrapSkip(&ai.PausedError{Pause: *pause})
				}
				termProbe = true
			} else if termDecision == purposeRouteFallback {
				return ai.Reply{}, fallback.WrapSkip(s.terminalCooldown.CooldownError(termKey))
			}
			releaseTerm := func(until time.Time) {
				if termProbe {
					s.terminalCooldown.DeferProbeUntil(termKey, termToken, until)
				}
			}
			sorting, through, sharesSorting := s.acquireSorting(callCtx, id, ready[idx].source, cfg, key)
			if sharesSorting && !through {
				releaseTerm(time.Time{})
				return ai.Reply{}, fallback.WrapSkip(ErrPurposeCircuitOpen)
			}
			var shared []sharedCircuit
			if sharesSorting {
				shared = []sharedCircuit{sorting}
			}
			circuitProbe, probeToken := false, uint64(0)
			decision, token := s.purposeHealth.Acquire(key)
			if decision == PurposeRouteProbe {
				if pause := ai.HeldActive(cfg); pause != nil {
					s.purposeHealth.deferProbeUntil(key, token, pause.Until)
					s.purposeHealth.releaseShared(shared)
					releaseTerm(pause.Until)
					return ai.Reply{}, fallback.WrapSkip(&ai.PausedError{Pause: *pause})
				}
				circuitProbe, probeToken = true, token
			} else if decision == purposeRouteFallback {
				s.purposeHealth.releaseShared(shared)
				releaseTerm(time.Time{})
				return ai.Reply{}, fallback.WrapSkip(ErrPurposeCircuitOpen)
			} else if pause := ai.HeldActive(cfg); pause != nil {
				s.purposeHealth.releaseShared(shared)
				releaseTerm(pause.Until)
				return ai.Reply{}, fallback.WrapSkip(&ai.PausedError{Pause: *pause})
			}
			sub := s.countedClientWithHealth(id, operation, target.Provider, cfg, key, circuitProbe, probeToken, false, termProbe, termToken, shared...)
			reply, err := sub.Chat(callCtx, callReq)
			if err == nil {
				if idx > 0 {
					s.purposeHealth.NoteFallbackRouted(primaryKey, target.Provider+"/"+target.Model, nil)
				} else {
					s.purposeHealth.clearActiveFallback(primaryKey)
				}
			}
			return reply, err
		}, func(from, to proto.FallbackTarget, err error) {
			s.host.Logf("model fallback %s (%s): %s/%s failed (%s); degrading to %s/%s",
				name, id, from.Provider, from.Model, ai.LogReason(err), to.Provider, to.Model)
		})
	})
	return client, firstCfg, nil
}

// ---- HTTP diagnostic & configuration routes ----

func (c *Component) PurposeHealthRoutes() {
	c.host.Handle("GET /api/v1/model-config/health", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		purposeFilter := strings.TrimSpace(r.URL.Query().Get("purpose"))
		fallbacks := c.purposeFallbacks(r.Context())
		if purposeFilter != "" {
			filtered := map[string][]assistantwire.PurposeFallbackBinding{}
			if list := fallbacks[purposeFilter]; len(list) > 0 {
				filtered[purposeFilter] = list
			}
			if cat := ModelCategoryID(purposeFilter); cat != purposeFilter {
				if list := fallbacks[cat]; len(list) > 0 {
					filtered[cat] = list
				}
			}
			if list := fallbacks["*"]; len(list) > 0 {
				filtered["*"] = list
			}
			fallbacks = filtered
		}
		for k, list := range c.launcherPurposeFallbacksMap(r.Context(), purposeFilter) {
			if len(list) > 0 {
				fallbacks[k] = list
			}
		}
		apierr.WriteJSON(w, assistantwire.PurposeHealthResponse{
			Records:   c.purposeHealth.Snapshots(purposeFilter),
			Alerts:    c.purposeHealth.RecentAlerts(purposeFilter),
			Fallbacks: fallbacks,
		})
	})

	c.host.Handle("PUT /api/v1/model-config/purpose-fallbacks", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		var req assistantwire.PurposeFallbacksRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&req); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		normalized, err := c.validatePurposeFallbacks(r.Context(), req.Fallbacks)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		st := c.host.Store()
		if st == nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("assistant-models.err_no_database"))
			return
		}
		if err := st.PutSetting(r.Context(), PurposeFallbacksKey, normalized); err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		apierr.WriteJSON(w, assistantwire.PurposeFallbacksResponse{Fallbacks: normalized})
	})

	c.SpendingCapRoutes()
}

func (c *Component) validatePurposeFallbacks(ctx context.Context, raw map[string][]assistantwire.PurposeFallbackBinding) (map[string][]assistantwire.PurposeFallbackBinding, error) {
	if len(raw) > MaxPurposeFallbackKeys {
		return nil, i18n.Err("assistant-models.err_candidates_count", i18n.Args{"most": MaxPurposeFallbackKeys})
	}
	hidden := c.HiddenLaunchers(ctx)
	allowedEfforts := effortLevelsForKind("api")
	out := map[string][]assistantwire.PurposeFallbackBinding{}
	for key, list := range raw {
		if key == "" || strings.TrimSpace(key) != key {
			return nil, i18n.Err("assistant-models.err_purpose_not_found")
		}
		if key != "*" {
			p, err := c.ModelPurposeDef(ctx, key)
			if err != nil {
				return nil, err
			}
			if p.Kind != "api" {
				return nil, i18n.Err("assistant-models.err_not_api")
			}
		}
		if len(list) == 0 {
			continue
		}
		if len(list) > maxPurposeFallbacks {
			return nil, i18n.Err("assistant-models.err_candidates_count", i18n.Args{"most": maxPurposeFallbacks})
		}
		clean := make([]assistantwire.PurposeFallbackBinding, 0, len(list))
		for _, item := range list {
			entry := assistantwire.PurposeFallbackBinding{
				Provider: strings.TrimSpace(item.Provider),
				Model:    strings.TrimSpace(item.Model),
				Effort:   strings.TrimSpace(item.Effort),
			}
			if entry.Provider == "" {
				return nil, i18n.Err("assistant-models.err_provider_missing")
			}
			if name, ok := strings.CutPrefix(entry.Provider, "launcher."); ok && slices.Contains(hidden, name) {
				return nil, i18n.Err("assistant-models.err_candidates_not_callable", i18n.Args{"provider": entry.Provider})
			}
			b := assistantwire.ModelBinding{Provider: entry.Provider, Model: entry.Model, Effort: entry.Effort}
			if err := checkExternalPurpose(b); err != nil {
				return nil, err
			}
			if b.Model != "" {
				if err := CheckModelID(b.Model); err != nil {
					return nil, err
				}
			}
			if entry.Effort != "" {
				if proto.IsOrchestratorModelID(entry.Model) || !slices.Contains(allowedEfforts, entry.Effort) {
					return nil, i18n.Err("assistant-models.err_effort_unsupported")
				}
			}
			cfg, err := c.ApiConfig(ctx, b)
			if err != nil {
				return nil, err
			}
			if cfg.RunLauncher != "" || !cfg.Configured() {
				return nil, i18n.Err("assistant-models.err_candidates_not_callable", i18n.Args{"provider": entry.Provider})
			}
			if slices.Contains(clean, entry) {
				continue
			}
			clean = append(clean, entry)
		}
		if len(clean) > 0 {
			out[key] = clean
		}
	}
	return out, nil
}

func CleanLimitFallbacks(names []string) []string {
	var out []string
	for _, name := range names {
		if name = strings.TrimSpace(name); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

package models

import (
	"cmp"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/breakerreg"
)

// Terminal model-unavailable cooldown (#31977).
//
// A deterministic "the selected model is not supported for this account/key" answer (ai.FailureModelUnavailable,
// e.g. a free ChatGPT account routed to codex/gpt-6.1-sol) is a terminal fact about one (provider, model) pair:
// retrying it will not help, and every purpose sharing that pair (info.tag, inbox.triage, capture.sort, …) must
// stop spending requests on it. The pair is therefore cooled down across purposes, unlike PurposeHealthBook which
// tracks one purpose's error-rate window.
//
// State machine mirrors the purpose circuit: closed serves normally; the first terminal failure opens a cooldown;
// while open every acquire routes to a caller-configured fallback or fails fast; once the cooldown elapses exactly
// one half-open probe is admitted, whose success closes the book and whose failure re-opens it for another term.
const (
	// ModelTerminalCooldownKey is the hub setting (JSON object {"cooldown":"15m"}) overriding the default term.
	ModelTerminalCooldownKey = "assistant.model_terminal_cooldown"
	// ModelTerminalCooldownDefault is the cooldown after a deterministic model-unavailable answer.
	ModelTerminalCooldownDefault = 15 * time.Minute
	modelTerminalCooldownMin     = time.Minute
	modelTerminalCooldownMax     = 2 * time.Hour
	// modelTerminalCooldownEnv is an operator override (Go duration), highest precedence.
	modelTerminalCooldownEnv = "PERSONA_MODEL_TERMINAL_COOLDOWN"
	// modelTerminalConfigTTL bounds how often the stored setting is read.
	modelTerminalConfigTTL = 30 * time.Second
)

// terminalCooldownKey is the model/account channel the terminal fact belongs to, independent of purpose.
type terminalCooldownKey struct {
	Provider string
	Model    string
}

type terminalCooldownEntry struct {
	state           assistantwire.PurposeCircuitState
	openedAt        time.Time
	openUntil       time.Time
	probing         bool
	probeStarted    time.Time
	probeSeq        uint64
	failures        int
	lastFailedAt    time.Time
	canaryOnly      bool
	probeFromCanary bool
	reason          string
}

// terminalCooldownBook is the in-memory (provider, model) terminal-failure cooldown. Its zero value is ready.
type terminalCooldownBook struct {
	mu      sync.Mutex
	entries map[terminalCooldownKey]*terminalCooldownEntry
	// Now is the clock; tests inject a fixed/advancing clock.
	Now func() time.Time
	// Cooldown overrides the default term when positive (tests and the resolved setting).
	Cooldown time.Duration
	// ProbeTimeout bounds an in-flight half-open probe before another may be admitted.
	ProbeTimeout time.Duration
	// disabled gates both new trips and the routing decision. The zero value means enabled so a bare book keeps
	// the shipped behavior; SetEnabled(false) drops open entries so turning the switch off releases cooling pairs at
	// once.
	disabled bool
}

func (b *terminalCooldownBook) clock() time.Time {
	if b.Now != nil {
		return b.Now().UTC()
	}
	return time.Now().UTC()
}

func (b *terminalCooldownBook) term() time.Duration {
	return cmp.Or(max(0, b.Cooldown), ModelTerminalCooldownDefault)
}

// SetCooldown updates the active term under the book lock (config refresh).
func (b *terminalCooldownBook) SetCooldown(d time.Duration) {
	b.mu.Lock()
	b.Cooldown = d
	b.mu.Unlock()
}

func (b *terminalCooldownBook) dropNonCanaryLocked() {
	for k, e := range b.entries {
		if !e.canaryOnly {
			delete(b.entries, k)
		}
	}
}

// Configure applies the resolved term and gate in one critical section. Disabling drops every non-canary open entry so
// pairs already cooling down from model-unavailable are served again immediately, while active canary-enforced entries stay isolated.
func (b *terminalCooldownBook) Configure(d time.Duration, enabled bool) {
	b.mu.Lock()
	b.Cooldown, b.disabled = d, !enabled
	if !enabled {
		b.dropNonCanaryLocked()
	}
	b.mu.Unlock()
}

// SetEnabled switches the gate. Disabling drops every non-canary open entry so pairs already cooling down from
// model-unavailable are served again immediately, while active canary-enforced entries stay isolated.
func (b *terminalCooldownBook) SetEnabled(on bool) {
	b.mu.Lock()
	b.disabled = !on
	if !on {
		b.dropNonCanaryLocked()
	}
	b.mu.Unlock()
}

// Enabled reports whether trips and routing gates are active.
func (b *terminalCooldownBook) Enabled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !b.disabled
}

func (b *terminalCooldownBook) probeLimit() time.Duration {
	return cmp.Or(max(0, b.ProbeTimeout), purposeCircuitProbeTimeout)
}

func (b *terminalCooldownBook) entryLocked(key terminalCooldownKey) *terminalCooldownEntry {
	e := b.entries[key]
	if e == nil {
		if b.entries == nil {
			b.entries = map[terminalCooldownKey]*terminalCooldownEntry{}
		}
		e = &terminalCooldownEntry{state: assistantwire.PurposeCircuitClosed}
		b.entries[key] = e
	}
	return e
}

// Acquire decides the route for one call on key: purposeRoutePrimary (send), PurposeRouteProbe (the single
// half-open recovery probe) or purposeRouteFallback (cooling down: use a fallback or fail fast).
func (b *terminalCooldownBook) Acquire(key terminalCooldownKey) (int, uint64) {
	if key.Provider == "" || key.Model == "" {
		return purposeRoutePrimary, 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.disabled {
		if e := b.entries[key]; e == nil || !e.canaryOnly {
			return purposeRoutePrimary, 0
		}
	}
	e := b.entryLocked(key)
	now := b.clock()
	switch e.state {
	case assistantwire.PurposeCircuitOpen:
		if now.Before(e.openUntil) {
			return purposeRouteFallback, 0
		}
		e.state, e.probing, e.probeStarted = assistantwire.PurposeCircuitHalfOpen, true, now
		e.probeFromCanary = e.canaryOnly
		if !b.disabled {
			e.canaryOnly = false
		}
		e.probeSeq++
		return PurposeRouteProbe, e.probeSeq
	case assistantwire.PurposeCircuitHalfOpen:
		if !e.probing || (!e.probeStarted.IsZero() && now.Sub(e.probeStarted) >= b.probeLimit()) {
			e.probing, e.probeStarted = true, now
			e.probeFromCanary = e.canaryOnly || e.probeFromCanary
			if !b.disabled {
				e.canaryOnly = false
			}
			e.probeSeq++
			return PurposeRouteProbe, e.probeSeq
		}
		return purposeRouteFallback, 0
	default:
		return purposeRoutePrimary, 0
	}
}

// Trip opens the cooldown for key from a deterministic model-unavailable failure. A repeated terminal failure
// while already open extends the term from now; a half-open probe failure re-opens for another term. It reports
// whether this trip starts a new cooldown period (a closed/half-open entry transitioning to open), which is the one
// moment that owes the owner a reminder; repeated trips inside the same open period return false.
func (b *terminalCooldownBook) Trip(key terminalCooldownKey) bool {
	if key.Provider == "" || key.Model == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.disabled {
		return false
	}
	e := b.entryLocked(key)
	now := b.clock()
	newPeriod := e.state != assistantwire.PurposeCircuitOpen || e.canaryOnly
	e.failures++
	e.canaryOnly, e.probeFromCanary, e.reason = false, false, "model_unavailable"
	e.lastFailedAt, e.state, e.openedAt, e.openUntil = now, assistantwire.PurposeCircuitOpen, now, now.Add(b.term())
	e.probing, e.probeStarted = false, time.Time{}
	return newPeriod
}

// TripCanary opens an isolated canary cooldown for key when key is currently closed or already canary-owned.
// It never overwrites an active production model-unavailable cooldown or an in-flight non-canary half-open probe.
func (b *terminalCooldownBook) TripCanary(key terminalCooldownKey, reason string) bool {
	if key.Provider == "" || key.Model == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entryLocked(key)
	if e.state != assistantwire.PurposeCircuitClosed && !e.canaryOnly {
		return false
	}
	now := b.clock()
	e.failures++
	e.canaryOnly, e.probeFromCanary, e.reason = true, false, "canary:"+cmp.Or(strings.TrimSpace(reason), "unhealthy")
	e.lastFailedAt, e.state, e.openedAt, e.openUntil = now, assistantwire.PurposeCircuitOpen, now, now.Add(b.term())
	e.probing, e.probeStarted = false, time.Time{}
	return true
}

// RecordProbe observes the single half-open probe: success closes the book and resets the streak; failure re-opens.
// A stale token (a probe superseded by timeout) is ignored.
func (b *terminalCooldownBook) RecordProbe(key terminalCooldownKey, token uint64, success bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil || !e.probing || (token != 0 && e.probeSeq != token) {
		return
	}
	now := b.clock()
	e.probing, e.probeStarted, e.probeFromCanary = false, time.Time{}, false
	if success {
		e.state, e.openUntil, e.failures = assistantwire.PurposeCircuitClosed, time.Time{}, 0
		e.canaryOnly, e.reason = false, ""
		return
	}
	if !b.disabled {
		e.canaryOnly = false
		if e.reason == "" || strings.HasPrefix(e.reason, "canary:") {
			e.reason = "probe_failed"
		}
	}
	e.lastFailedAt, e.state, e.openedAt, e.openUntil = now, assistantwire.PurposeCircuitOpen, now, now.Add(b.term())
}

// ClearCanary closes an open or half-open cooldown for key ONLY when it is canary-owned,
// preserving any production model-unavailable cooldown that superseded it.
func (b *terminalCooldownBook) ClearCanary(key terminalCooldownKey) {
	if key.Provider == "" || key.Model == "" {
		return
	}
	b.mu.Lock()
	if e := b.entries[key]; e != nil && e.canaryOnly {
		e.state, e.openUntil, e.failures = assistantwire.PurposeCircuitClosed, time.Time{}, 0
		e.probing, e.probeStarted, e.probeFromCanary = false, time.Time{}, false
		e.canaryOnly, e.reason = false, ""
	}
	b.mu.Unlock()
}

// ReleaseProbe clears an in-flight probe that never reached the upstream (local pause, cancellation, panic), so the
// next acquire can probe again immediately. A matching token is required.
func (b *terminalCooldownBook) ReleaseProbe(key terminalCooldownKey, token uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil || !e.probing || (token != 0 && e.probeSeq != token) {
		return
	}
	e.probing, e.probeStarted = false, time.Time{}
	if e.probeFromCanary {
		e.canaryOnly, e.probeFromCanary = true, false
	}
	if e.state == assistantwire.PurposeCircuitHalfOpen {
		e.state = assistantwire.PurposeCircuitOpen
	}
}

// DeferProbeUntil releases an in-flight probe that cannot run (local ai.Held pause, offline via machine) and re-arms
// the open term until at least until (or a fresh full term when zero), preventing a tight probe loop.
func (b *terminalCooldownBook) DeferProbeUntil(key terminalCooldownKey, token uint64, until time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil || !e.probing || (token != 0 && e.probeSeq != token) {
		return
	}
	now := b.clock()
	e.probing, e.probeStarted = false, time.Time{}
	if e.probeFromCanary {
		e.canaryOnly, e.probeFromCanary = true, false
	}
	e.state = assistantwire.PurposeCircuitOpen
	next := until.UTC()
	if next.IsZero() || !next.After(now) {
		next = now.Add(b.term())
	}
	if next.After(e.openUntil) {
		e.openUntil = next
	}
}

// CoolingDown reports whether key is open and its term has not elapsed (the caller must skip the call). Half-open
// with an in-flight probe also counts as cooling down.
func (b *terminalCooldownBook) CoolingDown(key terminalCooldownKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.entries[key]
	if e == nil || e.state == assistantwire.PurposeCircuitClosed || (b.disabled && !e.canaryOnly) {
		return false
	}
	return b.coolingEntryLocked(e)
}

// CoolingDownNonCanary reports whether key is actively cooling from a non-canary (production) terminal failure.
func (b *terminalCooldownBook) CoolingDownNonCanary(key terminalCooldownKey) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.disabled {
		return false
	}
	e := b.entries[key]
	if e == nil || e.canaryOnly || e.state == assistantwire.PurposeCircuitClosed {
		return false
	}
	return b.coolingEntryLocked(e)
}

func (b *terminalCooldownBook) coolingEntryLocked(e *terminalCooldownEntry) bool {
	now := b.clock()
	switch e.state {
	case assistantwire.PurposeCircuitOpen:
		return now.Before(e.openUntil)
	case assistantwire.PurposeCircuitHalfOpen:
		return e.probing && (e.probeStarted.IsZero() || now.Sub(e.probeStarted) < b.probeLimit())
	default:
		return false
	}
}

// ActiveKeys reports the keys currently in the open/half-open state, for diagnostics and tests.
func (b *terminalCooldownBook) ActiveKeys() []terminalCooldownKey {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]terminalCooldownKey, 0, len(b.entries))
	for k, e := range b.entries {
		if e.state != assistantwire.PurposeCircuitClosed {
			out = append(out, k)
		}
	}
	return out
}

func clampTerminalCooldown(d time.Duration) time.Duration {
	return min(max(d, modelTerminalCooldownMin), modelTerminalCooldownMax)
}

func parseTerminalCooldown(text string) time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(text)); err == nil {
		return clampTerminalCooldown(d)
	}
	return ModelTerminalCooldownDefault
}

func terminalCooldownFromEnv() time.Duration {
	if d, err := time.ParseDuration(strings.TrimSpace(os.Getenv(modelTerminalCooldownEnv))); err == nil {
		return clampTerminalCooldown(d)
	}
	return 0
}

// TerminalCooldownSnapshots returns read-only breaker snapshots for cooling (provider, model) pairs.
func (c *Component) TerminalCooldownSnapshots(now time.Time) []breakerreg.Snapshot {
	if c == nil {
		return nil
	}
	b := &c.terminalCooldown
	b.mu.Lock()
	var active []breakerreg.Snapshot
	if now.IsZero() {
		now = b.clock()
	}
	for k, e := range b.entries {
		if b.disabled && !e.canaryOnly {
			continue
		}
		scope := k.Provider + ":" + k.Model
		switch {
		case e.state == assistantwire.PurposeCircuitOpen && now.Before(e.openUntil):
			active = append(active, breakerreg.NewSnapshot("models.terminal_cooldown", scope, breakerreg.StateOpen, e.openedAt, cmp.Or(e.reason, "model_unavailable")))
		case e.state == assistantwire.PurposeCircuitOpen:
			active = append(active, breakerreg.NewSnapshot("models.terminal_cooldown", scope, breakerreg.StateHalfOpen, e.openedAt, "probe_due"))
		case e.state == assistantwire.PurposeCircuitHalfOpen:
			active = append(active, breakerreg.NewSnapshot("models.terminal_cooldown", scope, breakerreg.StateHalfOpen, cmp.Or(e.probeStarted, e.openedAt), "probing"))
		}
	}
	b.mu.Unlock()
	return breakerreg.SummarizeClosed("models.terminal_cooldown", active, breakerreg.DefaultMaxActive)
}

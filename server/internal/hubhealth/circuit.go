// Package hubhealth implements the four-threshold hysteresis circuit breaker for hub-monitored managers.
//
//persona:layer application
package hubhealth

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db/lockhealth"
)

// EnvSelfHealAutoRestart controls whether threshold 4 actively restarts a saturated child manager.
// Default is OFF (observe + /ready 503 + alert log + remote goroutine stack dump only).
const EnvSelfHealAutoRestart = "PERSONA_SELF_HEAL_AUTO_RESTART"

// AutoRestartEnabled reports whether self-heal threshold-4 auto-restart is enabled via environment.
func AutoRestartEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvSelfHealAutoRestart))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

// Config parameterizes the four-threshold manager health hysteresis circuit.
type Config struct {
	probeInterval, warnAfter, readyAfter, dumpAfter, restartAfter time.Duration
	recoverSamples, maxRestartsInWindow                           int
	restartCooldown, restartWindow                                time.Duration
}

// DefaultConfig returns the production four-threshold hysteresis configuration.
func DefaultConfig() Config {
	return Config{
		probeInterval: 5 * time.Second, warnAfter: 10 * time.Second, readyAfter: 20 * time.Second,
		dumpAfter: 40 * time.Second, restartAfter: 60 * time.Second, recoverSamples: 2,
		restartCooldown: 5 * time.Minute, restartWindow: 30 * time.Minute, maxRestartsInWindow: 3,
	}
}

// ProbeInterval returns the periodic deep-health probe cadence.
func (c Config) ProbeInterval() time.Duration { return c.probeInterval }

// Sample is one deep-health observation for a single monitored manager.
type Sample struct {
	now                              time.Time
	hubPGReachable, managerSaturated bool
	reason                           string
}

// NewSample constructs a health circuit evaluation sample.
func NewSample(now time.Time, hubPGReachable, managerSaturated bool, reason string) Sample {
	return Sample{now: now, hubPGReachable: hubPGReachable, managerSaturated: managerSaturated, reason: reason}
}

// DumpResult captures the outcome of a remote control-lane goroutine stack dump request.
type DumpResult struct {
	ok, truncated        bool
	goroutines           int
	stack, failureReason string
}

// DumpOK constructs a successful remote goroutine stack dump result.
func DumpOK(stack string, goroutines int, truncated bool) DumpResult {
	return DumpResult{ok: true, stack: stack, goroutines: goroutines, truncated: truncated}
}

// DumpFailed constructs a failed remote goroutine stack dump result with an explicit reason.
func DumpFailed(reason string) DumpResult { return DumpResult{failureReason: reason} }

func (r DumpResult) OK() bool              { return r.ok }
func (r DumpResult) Stack() string         { return r.stack }
func (r DumpResult) Goroutines() int       { return r.goroutines }
func (r DumpResult) FailureReason() string { return r.failureReason }

// State is a point-in-time snapshot of a manager's health circuit.
type State struct {
	ready, autoRestartEnabled                      bool
	stage, reason, lastDumpFailure                 string
	consecutiveBad, consecutiveGood, stackDumps    int
	restarts, restartsSuppressed                   int
	unhealthySince, lastStackDumpAt, lastRestartAt time.Time
}

func (s State) Ready() bool               { return s.ready }
func (s State) Stage() string             { return s.stage }
func (s State) Reason() string            { return s.reason }
func (s State) StackDumps() int           { return s.stackDumps }
func (s State) LastDumpFailure() string   { return s.lastDumpFailure }
func (s State) Restarts() int             { return s.restarts }
func (s State) RestartsSuppressed() int   { return s.restartsSuppressed }
func (s State) UnhealthySince() time.Time { return s.unhealthySince }

// WithPGUnreachable returns a read-only copy marked postgres_unreachable.
func (s State) WithPGUnreachable() State {
	s.ready, s.stage, s.reason = false, "postgres_unreachable", "postgres_unreachable"
	return s
}

func stageSeverity(stage string) int {
	switch stage {
	case "postgres_unreachable":
		return 5
	case "self_heal":
		return 4
	case "stack_dump":
		return 3
	case "not_ready":
		return 2
	case "warn":
		return 1
	default:
		return 0
	}
}

// WorstStage returns the higher-severity readiness stage between a and b.
func WorstStage(a, b string) string {
	if a == "" {
		a = "healthy"
	}
	if b == "" {
		b = "healthy"
	}
	if stageSeverity(b) > stageSeverity(a) {
		return b
	}
	return a
}

type stateWire struct {
	Ready                bool      `json:"ready"`
	Stage                string    `json:"stage"`
	Reason               string    `json:"reason,omitempty"`
	AutoRestartEnabled   bool      `json:"auto_restart_enabled"`
	ConsecutiveBad       int       `json:"consecutive_bad"`
	ConsecutiveGood      int       `json:"consecutive_good"`
	UnhealthySince       time.Time `json:"unhealthy_since,omitzero"`
	StackDumps           int       `json:"stack_dumps"`
	LastStackDumpAt      time.Time `json:"last_stack_dump_at,omitzero"`
	LastStackDumpFailure string    `json:"last_stack_dump_error,omitempty"`
	Restarts             int       `json:"restarts"`
	RestartsSuppressed   int       `json:"restarts_suppressed"`
	LastRestartAt        time.Time `json:"last_restart_at,omitzero"`
}

// MarshalJSON encodes State in the backward-compatible /api/v1/health/deep JSON shape.
func (s State) MarshalJSON() ([]byte, error) {
	return json.Marshal(stateWire{
		Ready: s.ready, Stage: s.stage, Reason: s.reason, AutoRestartEnabled: s.autoRestartEnabled,
		ConsecutiveBad: s.consecutiveBad, ConsecutiveGood: s.consecutiveGood, UnhealthySince: s.unhealthySince,
		StackDumps: s.stackDumps, LastStackDumpAt: s.lastStackDumpAt, LastStackDumpFailure: s.lastDumpFailure,
		Restarts: s.restarts, RestartsSuppressed: s.restartsSuppressed, LastRestartAt: s.lastRestartAt,
	})
}

// UnmarshalJSON decodes State from /api/v1/health/deep JSON responses.
func (s *State) UnmarshalJSON(data []byte) error {
	var w stateWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	*s = State{
		ready: w.Ready, stage: w.Stage, reason: w.Reason, autoRestartEnabled: w.AutoRestartEnabled,
		consecutiveBad: w.ConsecutiveBad, consecutiveGood: w.ConsecutiveGood, unhealthySince: w.UnhealthySince,
		stackDumps: w.StackDumps, lastStackDumpAt: w.LastStackDumpAt, lastDumpFailure: w.LastStackDumpFailure,
		restarts: w.Restarts, restartsSuppressed: w.RestartsSuppressed, lastRestartAt: w.LastRestartAt,
	}
	return nil
}

// ReportSaturated reports whether a manager's deep health report indicates DB unreachability,
// foreground pool saturation, or aged idle-in-tx sessions.
func ReportSaturated(rep assistantwire.HealthDeepReport) (bool, string) {
	if !rep.DBReachable {
		return true, "manager_db_unreachable"
	}
	for _, p := range rep.Pools {
		if (p.Role == assistantwire.PoolRoleForeground || p.Role == assistantwire.PoolRoleSingle) && p.MaxConns > 0 && p.Acquired >= p.MaxConns && p.Waiting > 0 {
			return true, "manager_fg_pool_saturated"
		}
	}
	if rep.AgedIdleInTx > 0 {
		return true, "manager_aged_idle_in_tx"
	}
	if reason := lockhealth.LockReason(rep.DBLockWaiting, rep.DBLockWaitRows); reason != "" {
		return true, "manager_" + reason
	}
	return false, ""
}

// Circuit implements the four-threshold hysteresis circuit breaker for one hub-monitored manager.
// Invariant: when Hub's own Postgres probe is unreachable, readiness flips 503 immediately and the
// saturation timer/counters freeze and reset so a Postgres outage NEVER causes a restart storm.
type Circuit struct {
	mu                                       sync.Mutex
	managerID                                string
	cfg                                      Config
	autoRestart                              func() bool
	onDump                                   func() DumpResult
	onRestart                                func() bool
	logf                                     func(string, ...any)
	ready, warnedThisEpisode, dumpedEpisode  bool
	restarting                               bool
	stage, reason                            string
	lastStackDump, lastDumpFailure           string
	consecutiveBad, consecutiveGood          int
	stackDumps, restarts, restartsSuppressed int
	unhealthySince, lastStackDumpAt          time.Time
	lastRestartAt                            time.Time
	restartHistory                           []time.Time
}

// NewCircuit creates a four-threshold health circuit attributed to managerID.
// onDump requests a remote control-lane goroutine stack dump on the target manager; onRestart is nil
// for external managers that the hub cannot restart locally.
func NewCircuit(managerID string, cfg Config, autoRestart func() bool, onDump func() DumpResult, onRestart func() bool, logf func(string, ...any)) *Circuit {
	if managerID == "" {
		managerID = assistantwire.AssistantID
	}
	if cfg.recoverSamples <= 0 {
		cfg.recoverSamples = 2
	}
	if autoRestart == nil {
		autoRestart = AutoRestartEnabled
	}
	return &Circuit{
		managerID: managerID, cfg: cfg, autoRestart: autoRestart,
		onDump: onDump, onRestart: onRestart, logf: logf, ready: true, stage: "healthy",
	}
}

// Evaluate advances the circuit with sample s. All callbacks (onDump, onRestart, logf) execute
// strictly outside c.mu so network RPCs never block readiness reads.
func (c *Circuit) Evaluate(s Sample) State {
	now := s.now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var doDump, doRestart bool
	var logMsg string

	c.mu.Lock()
	autoOn := c.autoRestart()
	if !s.hubPGReachable {
		c.ready, c.stage, c.reason = false, "postgres_unreachable", "postgres_unreachable"
		c.unhealthySince, c.consecutiveBad, c.consecutiveGood = time.Time{}, 0, 0
		c.warnedThisEpisode, c.dumpedEpisode = false, false
		st := c.snapshotLocked(autoOn)
		c.mu.Unlock()
		return st
	}
	if !s.managerSaturated {
		c.consecutiveBad = 0
		c.consecutiveGood++
		if c.ready || c.stage == "postgres_unreachable" || c.consecutiveGood >= c.cfg.recoverSamples {
			c.ready, c.stage, c.reason, c.unhealthySince = true, "healthy", "", time.Time{}
			c.warnedThisEpisode, c.dumpedEpisode = false, false
		}
		st := c.snapshotLocked(autoOn)
		c.mu.Unlock()
		return st
	}

	c.consecutiveGood = 0
	c.consecutiveBad++
	if c.unhealthySince.IsZero() {
		c.unhealthySince, c.warnedThisEpisode, c.dumpedEpisode = now, false, false
	}
	elapsed := now.Sub(c.unhealthySince)
	c.reason = s.reason
	if c.reason == "" {
		c.reason = "manager_pool_saturated"
	}
	if elapsed >= c.cfg.warnAfter {
		if c.stage == "healthy" || c.stage == "postgres_unreachable" {
			c.stage = "warn"
		}
		if !c.warnedThisEpisode {
			c.warnedThisEpisode = true
			logMsg = "health: [" + c.managerID + "] threshold-1 warn: manager unhealthy (" + c.reason + ")"
		}
	}
	if elapsed >= c.cfg.readyAfter {
		c.ready, c.stage = false, "not_ready"
	}
	if elapsed >= c.cfg.dumpAfter {
		c.stage = "stack_dump"
		if !c.dumpedEpisode {
			c.dumpedEpisode, c.lastStackDumpAt, doDump = true, now, true
			c.stackDumps++
		}
	}
	if elapsed >= c.cfg.restartAfter {
		c.stage = "self_heal"
		switch {
		case !autoOn:
			c.restartsSuppressed++
			if logMsg == "" {
				logMsg = "health: [" + c.managerID + "] threshold-4 reached but self-heal auto-restart is disabled (" + EnvSelfHealAutoRestart + "=off)"
			}
		case c.onRestart == nil:
			c.restartsSuppressed++
			if logMsg == "" {
				logMsg = "health: [" + c.managerID + "] threshold-4 reached (external manager: hub cannot auto-restart)"
			}
		case !c.restarting && c.canRestartLocked(now):
			c.restarting = true
			doRestart = true
		}
	}
	st := c.snapshotLocked(autoOn)
	c.mu.Unlock()

	if logMsg != "" && c.logf != nil {
		c.logf("%s", logMsg)
	}
	if doDump {
		res := DumpFailed("dump_callback_unconfigured")
		if c.onDump != nil {
			res = c.onDump()
		}
		c.mu.Lock()
		if res.ok {
			c.lastStackDump, c.lastDumpFailure = res.stack, ""
		} else {
			c.lastDumpFailure = res.failureReason
			if c.lastDumpFailure == "" {
				c.lastDumpFailure = "unknown_dump_failure"
			}
		}
		st = c.snapshotLocked(autoOn)
		c.mu.Unlock()
		if c.logf != nil {
			if res.ok {
				head := res.stack
				if len(head) > 4096 {
					head = head[:4096]
				}
				c.logf("health: [%s] threshold-3 remote goroutine stack dump (goroutines=%d truncated=%t):\n%s",
					c.managerID, res.goroutines, res.truncated, head)
			} else {
				c.logf("health: [%s] threshold-3 remote goroutine stack dump failed (%s)", c.managerID, st.lastDumpFailure)
			}
		}
	}
	if doRestart && c.onRestart != nil {
		restarted := false
		func() {
			defer func() {
				c.mu.Lock()
				c.restarting = false
				if restarted {
					c.restarts++
					c.lastRestartAt = now
					c.restartHistory = append(c.restartHistory, now)
					c.unhealthySince, c.warnedThisEpisode, c.dumpedEpisode = time.Time{}, false, false
					st = c.snapshotLocked(autoOn)
				}
				c.mu.Unlock()
			}()
			restarted = c.onRestart()
		}()
		if restarted && c.logf != nil {
			c.logf("health: [%s] threshold-4 triggered self-heal restart of child manager (count=%d)", c.managerID, st.restarts)
		}
	}
	return st
}

func (c *Circuit) canRestartLocked(now time.Time) bool {
	if !c.lastRestartAt.IsZero() && now.Sub(c.lastRestartAt) < c.cfg.restartCooldown {
		return false
	}
	if c.cfg.maxRestartsInWindow > 0 && c.cfg.restartWindow > 0 {
		cutoff := now.Add(-c.cfg.restartWindow)
		kept := c.restartHistory[:0]
		for _, ts := range c.restartHistory {
			if ts.After(cutoff) {
				kept = append(kept, ts)
			}
		}
		c.restartHistory = kept
		if len(c.restartHistory) >= c.cfg.maxRestartsInWindow {
			return false
		}
	}
	return true
}

func (c *Circuit) snapshotLocked(autoOn bool) State {
	return State{
		ready: c.ready, stage: c.stage, reason: c.reason, autoRestartEnabled: autoOn,
		consecutiveBad: c.consecutiveBad, consecutiveGood: c.consecutiveGood, unhealthySince: c.unhealthySince,
		stackDumps: c.stackDumps, lastStackDumpAt: c.lastStackDumpAt, lastDumpFailure: c.lastDumpFailure,
		restarts: c.restarts, restartsSuppressed: c.restartsSuppressed, lastRestartAt: c.lastRestartAt,
	}
}

// State returns the circuit's current snapshot without advancing thresholds.
func (c *Circuit) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked(c.autoRestart())
}

// LastStackDump returns the most recent successful remote goroutine stack dump text.
func (c *Circuit) LastStackDump() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastStackDump
}

// Registry manages per-manager health circuits with strict lock discipline: mu guards only the
// circuits map, never RPCs or Circuit.Evaluate.
// HubLockCircuitID is the readiness-only Hub DB-lock circuit. It has no restart or stack-dump
// callbacks: restarting a manager cannot clear a Hub-side lock queue.
const HubLockCircuitID = "hub-db-lock"

type Registry struct {
	mu       sync.Mutex
	circuits map[string]*Circuit
}

// Get returns the circuit for id, creating it via build when absent.
func (r *Registry) Get(id string, build func() *Circuit) *Circuit {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.circuits == nil {
		r.circuits = make(map[string]*Circuit)
	}
	if c := r.circuits[id]; c != nil {
		return c
	}
	c := build()
	r.circuits[id] = c
	return c
}

// Snapshots returns every registered manager's current circuit state without holding r.mu during State reads.
func (r *Registry) Snapshots() map[string]State {
	r.mu.Lock()
	items := make(map[string]*Circuit, len(r.circuits))
	for id, c := range r.circuits {
		items[id] = c
	}
	r.mu.Unlock()
	out := make(map[string]State, len(items))
	for id, c := range items {
		out[id] = c.State()
	}
	return out
}

// PruneExcept removes disconnected external manager circuits while keeping keepID and connected IDs.
func (r *Registry) PruneExcept(keepID string, connected map[string]bool) {
	r.mu.Lock()
	for id := range r.circuits {
		if id != keepID && id != HubLockCircuitID && !connected[id] {
			delete(r.circuits, id)
		}
	}
	r.mu.Unlock()
}

// EvaluateHubLocks advances the Hub-local lock readiness circuit without ever restarting a manager.
func (r *Registry) EvaluateHubLocks(now time.Time, pgReachable, advance bool, reason string) State {
	c := r.Get(HubLockCircuitID, func() *Circuit {
		return NewCircuit(HubLockCircuitID, DefaultConfig(), func() bool { return false }, nil, nil, nil)
	})
	if !advance {
		return c.State()
	}
	return c.Evaluate(NewSample(now, pgReachable, reason != "", reason))
}

// EvaluateProbe advances or reads c from one manager probe observation.
func EvaluateProbe(c *Circuit, now time.Time, pgReachable, connected, unsupported, probeFailed bool, rep assistantwire.HealthDeepReport, advance bool) State {
	if !advance {
		st := c.State()
		if !pgReachable {
			return st.WithPGUnreachable()
		}
		return st
	}
	var saturated bool
	var reason string
	if !pgReachable {
		reason = "postgres_unreachable"
	} else if connected && !unsupported {
		if probeFailed {
			saturated, reason = true, "manager_probe_failed"
		} else {
			saturated, reason = ReportSaturated(rep)
		}
	}
	return c.Evaluate(NewSample(now, pgReachable, saturated, reason))
}

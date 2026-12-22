package quotaroute

import (
	"slices"
	"strings"
)

// Workloads a guardrail can pause. An empty query workload means the interactive main session, the most protected
// class.
const (
	WorkloadBackgroundRoutine = "background_routine"
	WorkloadSubagentBatch     = "subagent_batch"
	WorkloadInteractiveMain   = "interactive_main"
)

// Guardrail modes.
const (
	// GuardrailModeSoftTiered pauses background work at a tier while keeping the interactive main session running.
	GuardrailModeSoftTiered = "soft_tiered"
	// GuardrailModeHardPool takes the whole pool out for the workloads it names, interactive work included.
	GuardrailModeHardPool = "hard_pool"
)

// Guardrail levels. Unknown is also the normalization of a level this package does not know.
const (
	GuardrailLevelNormal            = "normal"
	GuardrailLevelPauseBackground   = "pause_background"
	GuardrailLevelPauseSubagentWarn = "pause_subagent_warn"
	GuardrailLevelInteractiveOnly   = "interactive_only"
	GuardrailLevelBlocked           = "blocked"
	GuardrailLevelUnknown           = "unknown"
)

// GuardrailsMost bounds each top-level guardrail list independently.
const GuardrailsMost = 64

// Guardrail is one pool-level reading of the source's protection policy. Its fields are unexported so a document can
// only be read through the defensive getters below.
type Guardrail struct {
	id          string
	provider    string
	attached    bool
	models      []string
	mode        string
	level       string
	paused      []string
	warning     bool
	window      int
	observed    *float64
	maxObserved *float64
	threshold   *float64
	active      int
	schedulable int
	parked      int
	excluded    int
	unobserved  int
	incomplete  bool
	reason      string
}

// AccountGuardrail is one account's part of a guardrail. It deliberately has no account identifier: quota/1 keeps
// account_id private, and this value exposes only the routing-relevant state.
type AccountGuardrail struct {
	schedulable bool
	excluded    bool
	level       string
	observed    *float64
	warning     bool
	reason      string
}

// GuardrailDecision is the engine's answer for one workload. Soft says a soft-tiered guardrail paused the work; a
// hard-pool pause is not soft. Warning keeps the source's advisory flag separate from the block.
type GuardrailDecision struct {
	blocked bool
	soft    bool
	warning bool
	level   string
}

// Blocked reports whether the guardrail pauses the queried workload.
func (d GuardrailDecision) Blocked() bool { return d.blocked }

// Soft reports whether a soft-tiered guardrail paused the workload.
func (d GuardrailDecision) Soft() bool { return d.soft }

// Warning reports whether the source asked for an advisory warning.
func (d GuardrailDecision) Warning() bool { return d.warning }

// Level is the source's normalized level for a decision that applied. It is empty when the guardrail failed open
// (stale, unknown or invalid), so a view can distinguish "no reading" from a normal-level reading.
func (d GuardrailDecision) Level() string { return d.level }

// ID is the guardrail's document id, empty for a pool-level guardrail that did not repeat one.
func (g Guardrail) ID() string { return g.id }

// Provider is the provider the guardrail belongs to.
func (g Guardrail) Provider() string { return g.provider }

// ScopeKey distinguishes transitions within one pool even when both document lists use the same ID.
func (g Guardrail) ScopeKey() string {
	if g.attached {
		return "pool"
	}
	if len(g.models) > 0 {
		return "model:" + g.id
	}
	return "doc:" + g.id
}

// Models returns the globs of a model guardrail. Pool and provider rules have none.
func (g Guardrail) Models() []string { return slices.Clone(g.models) }

// Mode is GuardrailModeSoftTiered or GuardrailModeHardPool.
func (g Guardrail) Mode() string { return g.mode }

// Level is one of the GuardrailLevel constants; an unrecognized source level normalizes to unknown.
func (g Guardrail) Level() string { return g.level }

// PausedWorkloads is the deduplicated whitelist of workloads the source says it pauses, in document order.
func (g Guardrail) PausedWorkloads() []string { return slices.Clone(g.paused) }

// Warning reports whether the source asked for an advisory warning at this level.
func (g Guardrail) Warning() bool { return g.warning }

// WindowMinutes is the window the reading covers, zero when the source did not state one.
func (g Guardrail) WindowMinutes() int { return g.window }

// ObservedPercent is the observed percentage the pool decision used, nil when not known.
func (g Guardrail) ObservedPercent() *float64 { return clonePercent(g.observed) }

// MaxObservedPercent is the highest observed percentage among the pool's active accounts, nil when not known.
func (g Guardrail) MaxObservedPercent() *float64 { return clonePercent(g.maxObserved) }

// ThresholdPercent is the tier threshold that produced the current level, nil when not applicable.
func (g Guardrail) ThresholdPercent() *float64 { return clonePercent(g.threshold) }

// ActiveAccounts is how many active accounts the source counted.
func (g Guardrail) ActiveAccounts() int { return g.active }

// SchedulableAccounts is how many active accounts the source considers schedulable.
func (g Guardrail) SchedulableAccounts() int { return g.schedulable }

// ParkedAccounts is how many active accounts are parked by a cooldown, upstream state or a protection line.
func (g Guardrail) ParkedAccounts() int { return g.parked }

// ExcludedAccounts is how many accounts the source excluded from the guardrail population.
func (g Guardrail) ExcludedAccounts() int { return g.excluded }

// UnobservedAccounts is how many active accounts had no fresh reading for the guardrail window.
func (g Guardrail) UnobservedAccounts() int { return g.unobserved }

// Incomplete reports that some readings were missing or truncated. It is not the same as an unknown level: when the
// level is known, the guardrail still applies.
func (g Guardrail) Incomplete() bool { return g.incomplete }

// Reason is the source's short machine-readable explanation, empty when it gave none.
func (g Guardrail) Reason() string { return g.reason }

// Schedulable reports whether the source still sends work to this account.
func (a AccountGuardrail) Schedulable() bool { return a.schedulable }

// Excluded reports whether the source excluded this account from routing and from the guardrail population.
func (a AccountGuardrail) Excluded() bool { return a.excluded }

// Level is the account's guardrail level, normalized like a pool guardrail's.
func (a AccountGuardrail) Level() string { return a.level }

// ObservedPercent is the account's observed percentage for the guardrail window, nil when not known.
func (a AccountGuardrail) ObservedPercent() *float64 { return clonePercent(a.observed) }

// Warning reports whether the source attached a warning to this account.
func (a AccountGuardrail) Warning() bool { return a.warning }

// Reason is the source's short explanation for the account state.
func (a AccountGuardrail) Reason() string { return a.reason }

// EvaluateGuardrail applies one guardrail to workload. stale says the quota snapshot is too old. Stale, unknown and
// invalid guardrails fail open: they neither block nor warn. An incomplete reading with a known level does not fail
// open; the source's level and paused-workload list still decide.
//
// Soft-tiered guardrails can never block the interactive main session, even if a malformed or over-broad document
// names that workload or says interactive_only. Hard-pool guardrails have no such exemption: a blocked pool or a
// named paused workload stops interactive work too.
func EvaluateGuardrail(g Guardrail, workload string, stale bool) GuardrailDecision {
	if stale || g.level == GuardrailLevelUnknown || !knownGuardrailLevel(g.level) ||
		g.mode != GuardrailModeSoftTiered && g.mode != GuardrailModeHardPool {
		return GuardrailDecision{}
	}
	w := normalizeWorkload(workload)
	paused := slices.Contains(g.paused, w)
	out := GuardrailDecision{level: g.level, warning: g.warning}
	if g.mode == GuardrailModeSoftTiered {
		if w == WorkloadInteractiveMain {
			return out
		}
		out.blocked, out.soft = paused, paused
		return out
	}
	if g.level == GuardrailLevelBlocked || paused {
		out.blocked = true
	}
	return out
}

func normalizeWorkload(workload string) string {
	workload = strings.TrimSpace(workload)
	if workload == "" {
		return WorkloadInteractiveMain
	}
	return workload
}

func knownGuardrailLevel(level string) bool {
	switch level {
	case GuardrailLevelNormal, GuardrailLevelPauseBackground, GuardrailLevelPauseSubagentWarn,
		GuardrailLevelInteractiveOnly, GuardrailLevelBlocked, GuardrailLevelUnknown:
		return true
	}
	return false
}

func normalizeGuardrailLevel(level string) string {
	if knownGuardrailLevel(level) {
		return level
	}
	return GuardrailLevelUnknown
}

func clonePercent(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func (g Guardrail) clone() Guardrail {
	g.models = slices.Clone(g.models)
	g.paused = slices.Clone(g.paused)
	g.observed = clonePercent(g.observed)
	g.maxObserved = clonePercent(g.maxObserved)
	g.threshold = clonePercent(g.threshold)
	return g
}

func (a AccountGuardrail) clone() AccountGuardrail {
	a.observed = clonePercent(a.observed)
	return a
}

func cloneGuardrails(gs []Guardrail) []Guardrail {
	if gs == nil {
		return nil
	}
	out := make([]Guardrail, len(gs))
	for i, g := range gs {
		out[i] = g.clone()
	}
	return out
}

func (q Query) poolGuardrail(p Pool) (Guardrail, bool) {
	if g, ok := p.Guardrail(); ok {
		return g, true
	}
	provider := strings.TrimSpace(p.provider)
	if provider != "" && strings.TrimSpace(q.model) != "" {
		for _, g := range q.modelGuardrails {
			if strings.EqualFold(strings.TrimSpace(g.provider), provider) && len(g.models) > 0 && q.matches(g.models) {
				return g.clone(), true
			}
		}
	}
	return matchingProviderGuardrail(q.docGuardrails, provider)
}

func matchingProviderGuardrail(gs []Guardrail, provider string) (Guardrail, bool) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return Guardrail{}, false
	}
	for _, g := range gs {
		if strings.ToLower(strings.TrimSpace(g.provider)) == provider {
			return g.clone(), true
		}
	}
	return Guardrail{}, false
}

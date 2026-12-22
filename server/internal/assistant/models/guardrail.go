package models

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/launch"
	"github.com/nwverse/persona/server/internal/assistant/launch/launchadapt"
	"github.com/nwverse/persona/server/internal/assistant/quotaroute"
)

// Guardrail holds are re-read on this cadence when a source gives no recovery time. The hold is not a health
// failure: it only tells the scheduler when asking again is useful.
const guardrailRetryAfter = 10 * time.Minute

type guardrailEntryPointKey struct{}
type guardrailWorkloadKey struct{}

// withEntryPoint carries the launch entry into tier selection. ResolveLaunch calls it once; callers that do not
// resolve a launch leave it empty and are treated as the protected interactive main session.
func withEntryPoint(ctx context.Context, entryPoint string) context.Context {
	return withDraftEntryPoint(ctx, knownEntryPoint(entryPoint))
}

func withDraftEntryPoint(ctx context.Context, entryPoint launch.EntryPoint) context.Context {
	return context.WithValue(ctx, guardrailEntryPointKey{}, entryPoint)
}

func knownEntryPoint(name string) launch.EntryPoint {
	return launchadapt.EntryPointNamed(strings.TrimSpace(name))
}

// WithGuardrailWorkload names the work a background scheduler is about to start. It is an internal assistant
// boundary, not a public RPC: scheduler packages use it for runs whose entry point is not a launch tool. A person's
// start and an interactive entry point still take precedence.
func WithGuardrailWorkload(ctx context.Context, workload string) context.Context {
	return context.WithValue(ctx, guardrailWorkloadKey{}, strings.TrimSpace(workload))
}

var entryPointWorkloads = map[launch.EntryPoint]string{
	knownEntryPoint("http_sessions"):     quotaroute.WorkloadInteractiveMain,
	knownEntryPoint("lark_start"):        quotaroute.WorkloadInteractiveMain,
	knownEntryPoint("auto_review"):       quotaroute.WorkloadBackgroundRoutine,
	knownEntryPoint("launcher_repair"):   quotaroute.WorkloadBackgroundRoutine,
	knownEntryPoint("task_plan"):         quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("agent_start"):       quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("task_spawn"):        quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("dispatch_start"):    quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("a2a_send"):          quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("backend_workspace"): quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("session_review"):    quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("todo_handoff"):      quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("task_successor"):    quotaroute.WorkloadSubagentBatch,
	knownEntryPoint("timeout_continue"):  quotaroute.WorkloadSubagentBatch,
}

func entryPointFrom(ctx context.Context) launch.EntryPoint {
	ep, _ := ctx.Value(guardrailEntryPointKey{}).(launch.EntryPoint)
	return ep
}

func explicitWorkloadFrom(ctx context.Context) string {
	w, _ := ctx.Value(guardrailWorkloadKey{}).(string)
	switch strings.TrimSpace(w) {
	case quotaroute.WorkloadBackgroundRoutine, quotaroute.WorkloadSubagentBatch, quotaroute.WorkloadInteractiveMain:
		return w
	default:
		return ""
	}
}

// guardrailWorkload derives one of the three workload classes from the existing start context. Unknown and empty
// inputs deliberately become interactive_main: a new entry point must not silently lose the main session's soft
// exemption.
func guardrailWorkload(ctx context.Context, facts TierFacts) string {
	if personStart(ctx) || facts.Manual {
		return quotaroute.WorkloadInteractiveMain
	}
	if entryPointWorkloads[entryPointFrom(ctx)] == quotaroute.WorkloadInteractiveMain {
		return quotaroute.WorkloadInteractiveMain
	}
	if w := explicitWorkloadFrom(ctx); w != "" {
		return w
	}
	if facts.ScheduledChat || entryPointWorkloads[entryPointFrom(ctx)] == quotaroute.WorkloadBackgroundRoutine {
		return quotaroute.WorkloadBackgroundRoutine
	}
	if entryPointWorkloads[entryPointFrom(ctx)] == quotaroute.WorkloadSubagentBatch {
		return quotaroute.WorkloadSubagentBatch
	}
	return quotaroute.WorkloadInteractiveMain
}

// guardrailReading is the guardrail attached to one candidate's source-bound pool. found is false when no checked
// quota/1 document and no matching provider guardrail apply; those candidates behave exactly as before.
type guardrailReading struct {
	decision quotaroute.GuardrailDecision
	level    string
	found    bool
}

func (r guardrailReading) blocked() bool { return r.found && r.decision.Blocked() }
func (r guardrailReading) warning() bool { return r.found && r.decision.Warning() }

// workloadClass is the class a rank decision was made for. A preview always represents an interactive view, even
// when a scheduler asked for it, and an empty class fails safe to the main session.
func (in TierRankInput) workloadClass() string {
	if in.preview {
		return quotaroute.WorkloadInteractiveMain
	}
	switch in.workload {
	case quotaroute.WorkloadBackgroundRoutine, quotaroute.WorkloadSubagentBatch, quotaroute.WorkloadInteractiveMain:
		return in.workload
	default:
		return quotaroute.WorkloadInteractiveMain
	}
}

// guardrailFor evaluates only the pool quotaPoolFor binds to this launcher and model. That binding is the source
// isolation rule: a guardrail never crosses gateways, documents, providers or local subscriptions.
func (c *Component) guardrailFor(ctx context.Context, snaps []quotaSnapshot, machine, launcher, model, workload string, now time.Time) guardrailReading {
	return c.readGuardrail(ctx, snaps, machine, launcher, model, workload, now, true)
}

// Previews read the same source-bound decision without publishing transitions.
func (c *Component) readGuardrail(ctx context.Context, snaps []quotaSnapshot, machine, launcher, model, workload string, now time.Time, observe bool) guardrailReading {
	pool, snap, ok := c.quotaPoolFor(ctx, snaps, machine, launcher, model)
	if !ok {
		return guardrailReading{}
	}
	g, ok := snap.snap.PoolGuardrailForModel(pool, model)
	if !ok {
		return guardrailReading{}
	}
	stale := snap.stale || snap.snap.Stale(now)
	if observe && !stale {
		c.noteGuardrailTransition(snap.source, pool.ID(), g.ScopeKey(), g.Level())
	}
	// EvaluateGuardrail itself fails open for stale and unknown readings. Passing the snapshot age here keeps that
	// rule in the engine rather than reimplementing it at a call site.
	decision := quotaroute.EvaluateGuardrail(g, workload, stale)
	return guardrailReading{decision: decision, level: decision.Level(), found: true}
}

// guardrailRetryAt is the bounded recheck time for a guardrail block. Guardrails carry no account reset, so a
// fixed short hold prevents a scheduler hot loop without turning the block into a launcher health failure.
func guardrailRetryAt(now time.Time) time.Time { return now.Add(guardrailRetryAfter) }

// noteGuardrailTransition tracks each guardrail separately because models sharing a pool can use different rules.
func (c *Component) noteGuardrailTransition(source, pool, scope, level string) {
	if level == "" || level == quotaroute.GuardrailLevelUnknown {
		return
	}
	st := &c.quotaRouting
	key := source + "\x00" + pool + "\x00" + scope
	st.mu.Lock()
	prev := st.guardrailLevels[key]
	if prev == level {
		st.mu.Unlock()
		return
	}
	if len(st.guardrailLevels) >= 256 {
		st.guardrailLevels = nil
	}
	if st.guardrailLevels == nil {
		st.guardrailLevels = map[string]string{}
	}
	st.guardrailLevels[key] = level
	st.mu.Unlock()
	if prev == "" && level == quotaroute.GuardrailLevelNormal {
		return
	}
	if prev == "" {
		prev = "none"
	}
	c.host.Logf("quota guardrail source=%s pool=%s level=%s previous=%s", source, pool, level, prev)
}

// TaskGuardrailBlock checks a scheduler's resolved task launcher without reading ordinary usage windows or probing
// health. A non-nil pick means a declared guardrail pauses this workload; ordinary quota exhaustion is left to the
// existing headroom path. The caller's context may name a background workload with WithGuardrailWorkload.
func (s *Component) TaskGuardrailBlock(ctx context.Context, machine, launcher, model string) *TierPick {
	return s.guardrailBlockAt(ctx, time.Now(), machine, launcher, model)
}

func (s *Component) guardrailBlockAt(ctx context.Context, now time.Time, machine, launcher, model string) *TierPick {
	workload := guardrailWorkload(ctx, TierFacts{})
	reading := s.guardrailFor(ctx, s.quotaSnapshots(now), machine, launcher, model, workload, now)
	if !reading.blocked() {
		return nil
	}
	retry := guardrailRetryAt(now)
	check := TierCandidateCheck{Launcher: launcher, Model: model, guardrailLevel: reading.level}
	markGuardrailBlocked(&check, retry)
	return &TierPick{Bypass: true, QuotaBlocked: true,
		QuotaNote: quotaRefusal(s.host.Lang(ctx), now, retry), Checks: []TierCandidateCheck{check},
		Tier: ModelTier{Launcher: launcher, Model: model}, workload: workload,
		Args:             map[string]any{"recovers_at": retry.UTC().Format(time.RFC3339)},
		guardrailBlocked: true, guardrailLevel: reading.level, guardrailRetry: retry}
}

// absorbGuardrailBlock copies a resolved-launch block onto the tier pick the caller already holds.
func (p *TierPick) absorbGuardrailBlock(block *TierPick) {
	if p == nil || block == nil || !block.guardrailBlocked {
		return
	}
	p.QuotaBlocked, p.QuotaNote, p.workload = true, block.QuotaNote, block.workload
	if p.Bypass || len(p.Checks) == 0 {
		p.Checks = block.Checks
	}
	p.guardrailBlocked, p.guardrailLevel, p.guardrailRetry = true, block.guardrailLevel, block.guardrailRetry
	if p.Candidate >= 0 && p.Candidate < len(p.Checks) {
		p.Checks[p.Candidate].guardrailLevel = block.guardrailLevel
		markGuardrailBlocked(&p.Checks[p.Candidate], block.guardrailRetry)
	}
	if p.Args == nil {
		p.Args = map[string]any{}
	}
	p.Args["recovers_at"] = block.guardrailRetry.UTC().Format(time.RFC3339)
}

// GuardrailBlocked reports whether the selected start was stopped by a declared guardrail. Schedulers use this to
// skip or hold the run without recording a failure; it says nothing about launcher health.
func (p *TierPick) GuardrailBlocked() bool { return p != nil && p.guardrailBlocked }

// GuardrailRetryAt is when a scheduler may ask again after GuardrailBlocked. It is zero for other outcomes.
func (p *TierPick) GuardrailRetryAt() time.Time {
	if p == nil {
		return time.Time{}
	}
	return p.guardrailRetry
}

// markGuardrailBlocked turns a guardrail pause into the existing quota-block shape that selection and scheduling
// already understand. It does not record health, probe a launcher or count a failure.
func markGuardrailBlocked(check *TierCandidateCheck, retry time.Time) {
	check.Available = false
	check.CapacityCooldown = false
	check.QuotaReset = retry
}

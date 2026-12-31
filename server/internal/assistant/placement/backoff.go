package placement

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/admissionline"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	// DefaultSlowCandidateProbeTimeout bounds one candidate's read-only placement probes
	// when slow-candidate backoff is enabled and probe_timeout_ms is omitted.
	DefaultSlowCandidateProbeTimeout = time.Duration(admissionline.DefaultSlowCandidateProbeTimeoutMS) * time.Millisecond
	// DefaultSlowCandidateCooldown is the short per-(task, machine) cooldown applied after
	// a read-only probe timeout when cooldown_seconds is omitted.
	DefaultSlowCandidateCooldown = time.Duration(admissionline.DefaultSlowCandidateCooldownSeconds) * time.Second
	// DefaultSlowCandidateMaxCandidates bounds candidate attempts when max_candidates is omitted.
	DefaultSlowCandidateMaxCandidates = admissionline.DefaultSlowCandidateMaxCandidates

	cooldownBookMaxEntries = 4096
)

// SlowCandidatePolicy is the resolved runtime configuration for per-(task, machine)
// slow-candidate cooldown and read-only probe failover. The zero value is disabled.
type SlowCandidatePolicy struct {
	enabled       bool
	probeTimeout  time.Duration
	cooldown      time.Duration
	maxCandidates int
}

// ResolveSlowCandidatePolicy normalizes cfg into an immutable policy value.
// Nil or Enabled=false returns a disabled policy.
func ResolveSlowCandidatePolicy(cfg *assistantwire.SlowCandidateBackoffConfig) SlowCandidatePolicy {
	if cfg == nil || !cfg.Enabled {
		return SlowCandidatePolicy{}
	}
	probe := DefaultSlowCandidateProbeTimeout
	if cfg.ProbeTimeoutMS > 0 {
		probe = time.Duration(cfg.ProbeTimeoutMS) * time.Millisecond
	}
	cooldown := DefaultSlowCandidateCooldown
	if cfg.CooldownSeconds > 0 {
		cooldown = time.Duration(cfg.CooldownSeconds) * time.Second
	}
	maxCand := DefaultSlowCandidateMaxCandidates
	if cfg.MaxCandidates > 0 {
		maxCand = cfg.MaxCandidates
	}
	return SlowCandidatePolicy{
		enabled:       true,
		probeTimeout:  probe,
		cooldown:      cooldown,
		maxCandidates: maxCand,
	}
}

// Enabled reports whether slow-candidate cooldown and failover are turned on.
func (p SlowCandidatePolicy) Enabled() bool { return p.enabled }

// ProbeTimeout is the per-candidate read-only probe timeout before clamping to the overall budget.
func (p SlowCandidatePolicy) ProbeTimeout() time.Duration { return p.probeTimeout }

// Cooldown is how long a timed-out candidate is skipped for the same task.
func (p SlowCandidatePolicy) Cooldown() time.Duration { return p.cooldown }

// MaxCandidates is the maximum number of candidates probed in one fallback attempt.
func (p SlowCandidatePolicy) MaxCandidates() int { return p.maxCandidates }

type cooldownKey struct {
	todoID  string
	machine string
}

// CooldownBook tracks short per-(task, machine) probe-timeout cooldowns in memory.
// Callers supply the clock timestamp so tests advance time deterministically without sleeping.
// An atomic entry count keeps disabled and empty paths lock-free.
type CooldownBook struct {
	count   atomic.Int64
	mu      sync.Mutex
	entries map[cooldownKey]time.Time
}

// Mark places (todoID, machine) in cooldown until now+ttl. Empty keys or non-positive ttl are no-ops.
func (b *CooldownBook) Mark(todoID, machine string, now time.Time, ttl time.Duration) {
	if b == nil || todoID == "" || machine == "" || ttl <= 0 {
		return
	}
	until := now.Add(ttl)
	key := cooldownKey{todoID: todoID, machine: machine}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = make(map[cooldownKey]time.Time)
	}
	if existing, ok := b.entries[key]; ok {
		if until.After(existing) {
			b.entries[key] = until
		}
		return
	}
	if len(b.entries) >= cooldownBookMaxEntries {
		for k, exp := range b.entries {
			if !now.Before(exp) {
				delete(b.entries, k)
			}
		}
		if len(b.entries) >= cooldownBookMaxEntries {
			clear(b.entries)
		}
	}
	b.entries[key] = until
	b.count.Store(int64(len(b.entries)))
}

// CoolingDown reports whether (todoID, machine) is still in cooldown at now and returns its expiry.
// Expired entries are deleted lazily.
func (b *CooldownBook) CoolingDown(todoID, machine string, now time.Time) (time.Time, bool) {
	if b == nil || todoID == "" || machine == "" || b.count.Load() == 0 {
		return time.Time{}, false
	}
	key := cooldownKey{todoID: todoID, machine: machine}
	b.mu.Lock()
	defer b.mu.Unlock()
	exp, ok := b.entries[key]
	if !ok {
		return time.Time{}, false
	}
	if !now.Before(exp) {
		delete(b.entries, key)
		b.count.Store(int64(len(b.entries)))
		return time.Time{}, false
	}
	return exp, true
}

// ClearTask drops every cooldown entry recorded for todoID.
// When the book has no active entries it returns without acquiring the mutex.
func (b *CooldownBook) ClearTask(todoID string) {
	if b == nil || todoID == "" || b.count.Load() == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.entries {
		if k.todoID == todoID {
			delete(b.entries, k)
		}
	}
	b.count.Store(int64(len(b.entries)))
}

// Len returns the number of currently stored cooldown entries.
func (b *CooldownBook) Len() int {
	if b == nil {
		return 0
	}
	return int(b.count.Load())
}

// CandidateProbeDeadline computes the bounded deadline for one candidate's read-only probes:
// min(now+perCandidate, overallDeadline). ok is false when perCandidate <= 0 or no budget remains.
func CandidateProbeDeadline(now, overallDeadline time.Time, perCandidate time.Duration) (time.Time, bool) {
	if perCandidate <= 0 {
		return time.Time{}, false
	}
	if !overallDeadline.IsZero() && !overallDeadline.After(now) {
		return time.Time{}, false
	}
	target := now.Add(perCandidate)
	if !overallDeadline.IsZero() && target.After(overallDeadline) {
		target = overallDeadline
	}
	return target, true
}

// CandidateProbeContext derives a bounded read-only probe context from assignCtx without
// extending assignCtx's deadline or masking parentCtx cancellation.
func CandidateProbeContext(parentCtx, assignCtx context.Context, now time.Time, perCandidate time.Duration) (context.Context, context.CancelFunc, bool) {
	if parentCtx != nil && parentCtx.Err() != nil {
		return nil, func() {}, false
	}
	if assignCtx == nil || assignCtx.Err() != nil {
		return nil, func() {}, false
	}
	overallDeadline, hasOverall := assignCtx.Deadline()
	deadline, ok := CandidateProbeDeadline(now, overallDeadline, perCandidate)
	if !ok {
		return nil, func() {}, false
	}
	if hasOverall && !deadline.Before(overallDeadline) {
		ctx, cancel := context.WithCancel(assignCtx)
		return ctx, cancel, true
	}
	ctx, cancel := context.WithDeadline(assignCtx, deadline)
	return ctx, cancel, true
}

// WorkspacePrepared reports whether a task already owns a prepared or node-dispatched
// workspace, prohibiting automatic failover to another computer.
func WorkspacePrepared(created, reused, nodeDispatched bool) bool {
	return created || reused || nodeDispatched
}

// AssignFailureOutcome classifies why one candidate assignment attempt did not succeed,
// distinguishing pre-workspace read-only timeouts from unsafe side-effect or commit boundaries.
type AssignFailureOutcome struct {
	probeTimedOut    bool
	refused          bool
	workspaceTouched bool
	commitAttempted  bool
	versionConflict  bool
	parentCanceled   bool
	budgetExhausted  bool
}

// NewAssignFailureOutcome builds an immutable AssignFailureOutcome.
func NewAssignFailureOutcome(probeTimedOut, workspaceTouched, commitAttempted, versionConflict, parentCanceled, budgetExhausted bool) AssignFailureOutcome {
	return AssignFailureOutcome{
		probeTimedOut:    probeTimedOut,
		workspaceTouched: workspaceTouched,
		commitAttempted:  commitAttempted,
		versionConflict:  versionConflict,
		parentCanceled:   parentCanceled,
		budgetExhausted:  budgetExhausted,
	}
}

// NewAssignRefusalOutcome builds the outcome of a confirmed refusal made before any workspace
// preparation or commit attempt: the candidate cannot host the task, so the next ranked machine
// may be tried without marking this one as timed out.
func NewAssignRefusalOutcome(versionConflict, parentCanceled, budgetExhausted bool) AssignFailureOutcome {
	return AssignFailureOutcome{
		refused:         true,
		versionConflict: versionConflict,
		parentCanceled:  parentCanceled,
		budgetExhausted: budgetExhausted,
	}
}

// SafeToFailover reports whether automatic fallback may safely try the next healthy candidate.
// It is true when a read-only probe timed out or a confirmed refusal was returned before any
// workspace preparation or commit attempt, without a version conflict, parent cancellation, or
// exhausted overall budget.
func (o AssignFailureOutcome) SafeToFailover() bool {
	return (o.probeTimedOut || o.refused) &&
		!o.workspaceTouched &&
		!o.commitAttempted &&
		!o.versionConflict &&
		!o.parentCanceled &&
		!o.budgetExhausted
}

// ShouldCoolDown reports whether the timed-out candidate should enter per-(task, machine) cooldown.
// A confirmed refusal is not a timeout and never cools down. Overall budget exhaustion is excluded
// so a healthy trailing candidate truncated by an earlier slow candidate does not get penalized
// into cooldown.
func (o AssignFailureOutcome) ShouldCoolDown() bool {
	return o.probeTimedOut &&
		!o.parentCanceled &&
		!o.workspaceTouched &&
		!o.commitAttempted &&
		!o.versionConflict &&
		!o.budgetExhausted
}

// WorkspaceTouched reports whether workspace preparation had already begun.
func (o AssignFailureOutcome) WorkspaceTouched() bool { return o.workspaceTouched }

// CommitAttempted reports whether CAS commit had already begun.
func (o AssignFailureOutcome) CommitAttempted() bool { return o.commitAttempted }

// VersionConflict reports whether the queue version or assignment state conflicted at commit.
func (o AssignFailureOutcome) VersionConflict() bool { return o.versionConflict }

// ParentCanceled reports whether the parent request context was canceled.
func (o AssignFailureOutcome) ParentCanceled() bool { return o.parentCanceled }

// ProbeCandidateResult is the outcome of one candidate's read-only pre-assignment probe.
type ProbeCandidateResult struct {
	eligible        bool
	missingLauncher bool
	timedOut        bool
}

// NewProbeCandidateResult builds a ProbeCandidateResult.
func NewProbeCandidateResult(eligible, missingLauncher, timedOut bool) ProbeCandidateResult {
	return ProbeCandidateResult{
		eligible:        eligible,
		missingLauncher: missingLauncher,
		timedOut:        timedOut,
	}
}

// AssignCandidateResult is the outcome of attempting assignment on a probed candidate.
type AssignCandidateResult struct {
	assigned bool
	outcome  AssignFailureOutcome
	err      error
}

// NewAssignCandidateResult builds an AssignCandidateResult.
func NewAssignCandidateResult(assigned bool, outcome AssignFailureOutcome, err error) AssignCandidateResult {
	return AssignCandidateResult{assigned: assigned, outcome: outcome, err: err}
}

// FallbackRunResult summarizes one RunSlowCandidateFallback execution.
type FallbackRunResult struct {
	assigned         bool
	chosenMachine    string
	parentCanceled   bool
	versionConflict  bool
	stoppedUnsafe    bool
	anyTimedOut      bool
	allCoolingDown   bool
	earliestCooldown time.Time
	lastMachine      string
	lastErr          error
	attempts         int
}

// Assigned reports whether a candidate was committed and started.
func (r FallbackRunResult) Assigned() bool { return r.assigned }

// ChosenMachine is the committed machine ID when Assigned is true.
func (r FallbackRunResult) ChosenMachine() string { return r.chosenMachine }

// ParentCanceled reports whether execution stopped because the parent context ended.
func (r FallbackRunResult) ParentCanceled() bool { return r.parentCanceled }

// VersionConflict reports whether a queue version or assignment conflict stopped fallback.
func (r FallbackRunResult) VersionConflict() bool { return r.versionConflict }

// StoppedUnsafe reports whether fallback halted at a workspace side-effect or commit boundary.
func (r FallbackRunResult) StoppedUnsafe() bool { return r.stoppedUnsafe }

// AnyTimedOut reports whether at least one candidate timed out during read-only probing.
func (r FallbackRunResult) AnyTimedOut() bool { return r.anyTimedOut }

// AllCoolingDown reports whether every locally eligible candidate was skipped due to active cooldown.
func (r FallbackRunResult) AllCoolingDown() bool { return r.allCoolingDown }

// EarliestCooldown is the earliest expiry among skipped candidates when AllCoolingDown is true.
func (r FallbackRunResult) EarliestCooldown() time.Time { return r.earliestCooldown }

// LastMachine is the last candidate machine that failed or timed out.
func (r FallbackRunResult) LastMachine() string { return r.lastMachine }

// LastErr is the last assignment error returned, if any.
func (r FallbackRunResult) LastErr() error { return r.lastErr }

// Attempts is the number of candidate probe attempts executed in this pass.
func (r FallbackRunResult) Attempts() int { return r.attempts }

// RunSlowCandidateFallback iterates locally screened and ranked candidates within the shared
// assignCtx budget, applying per-candidate read-only probe deadlines, per-(task, machine) short
// cooldowns, and strict no-failover boundaries after workspace preparation or commit start.
func RunSlowCandidateFallback(
	parentCtx, assignCtx context.Context,
	clockNow func() time.Time,
	schedNow func() time.Time,
	todoID string,
	rankedIDs []string,
	canonical func(string) string,
	allowLauncherSwap bool,
	policy SlowCandidatePolicy,
	cooldowns *CooldownBook,
	onCoolingDown func(machineID string),
	onTimeout func(machineID string),
	probe func(probeCtx context.Context, machineID string, checkPresence bool) ProbeCandidateResult,
	assign func(assignCtx context.Context, machineID string, probeTimeout time.Duration) AssignCandidateResult,
) FallbackRunResult {
	var res FallbackRunResult
	if parentCtx != nil && parentCtx.Err() != nil {
		res.parentCanceled = true
		return res
	}
	if clockNow == nil {
		clockNow = time.Now
	}
	if schedNow == nil {
		schedNow = clockNow
	}
	if canonical == nil {
		canonical = func(id string) string { return id }
	}
	scanNow := schedNow()
	ready := make([]string, 0, len(rankedIDs))
	for _, id := range rankedIDs {
		if exp, hot := cooldowns.CoolingDown(todoID, canonical(id), scanNow); hot {
			if res.earliestCooldown.IsZero() || exp.Before(res.earliestCooldown) {
				res.earliestCooldown = exp
			}
			if onCoolingDown != nil {
				onCoolingDown(id)
			}
			continue
		}
		ready = append(ready, id)
	}
	if len(ready) == 0 && len(rankedIDs) > 0 {
		res.allCoolingDown = true
		return res
	}

	recordFailure := func(machineID string, err error) {
		res.lastMachine = machineID
		res.lastErr = err
	}
	counted := make(map[string]struct{})
	var relaxed []string
	tryCandidate := func(machineID string, checkPresence bool) bool {
		if parentCtx != nil && parentCtx.Err() != nil {
			res.parentCanceled = true
			return true
		}
		canon := canonical(machineID)
		_, alreadyCounted := counted[canon]
		if !alreadyCounted && policy.maxCandidates > 0 && len(counted) >= policy.maxCandidates {
			return false
		}
		probeCtx, cancelProbe, ok := CandidateProbeContext(parentCtx, assignCtx, clockNow(), policy.probeTimeout)
		if !ok {
			if parentCtx != nil && parentCtx.Err() != nil {
				res.parentCanceled = true
			}
			return true
		}
		if !alreadyCounted {
			counted[canon] = struct{}{}
			res.attempts = len(counted)
		}
		pr := probe(probeCtx, machineID, checkPresence)
		cancelProbe()
		if parentCtx != nil && parentCtx.Err() != nil {
			res.parentCanceled = true
			return true
		}
		if pr.timedOut {
			res.anyTimedOut = true
			recordFailure(machineID, nil)
			if onTimeout != nil {
				onTimeout(machineID)
			}
			if assignCtx.Err() != nil {
				return true
			}
			cooldowns.Mark(todoID, canon, schedNow(), policy.cooldown)
			return false
		}
		if !pr.eligible {
			if checkPresence && pr.missingLauncher && allowLauncherSwap {
				relaxed = append(relaxed, machineID)
			}
			return false
		}
		ar := assign(assignCtx, machineID, policy.probeTimeout)
		if ar.assigned {
			cooldowns.ClearTask(todoID)
			res.assigned = true
			res.chosenMachine = machineID
			return true
		}
		recordFailure(machineID, ar.err)
		if ar.outcome.parentCanceled || (parentCtx != nil && parentCtx.Err() != nil) {
			res.parentCanceled = true
			return true
		}
		if ar.outcome.versionConflict {
			res.versionConflict = true
			return true
		}
		if ar.outcome.ShouldCoolDown() {
			res.anyTimedOut = true
			cooldowns.Mark(todoID, canon, schedNow(), policy.cooldown)
			if onTimeout != nil {
				onTimeout(machineID)
			}
		}
		if ar.outcome.SafeToFailover() {
			return false
		}
		res.stoppedUnsafe = ar.outcome.workspaceTouched || ar.outcome.commitAttempted
		return true
	}

	for _, id := range ready {
		if _, ok := counted[canonical(id)]; !ok && policy.maxCandidates > 0 && len(counted) >= policy.maxCandidates {
			break
		}
		if tryCandidate(id, true) {
			return res
		}
	}
	if allowLauncherSwap {
		for _, id := range relaxed {
			if tryCandidate(id, false) {
				return res
			}
		}
	}
	return res
}

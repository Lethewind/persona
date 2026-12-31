package placement

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// ProbeTimeout bounds one pending-placement entry's read-only visibility,
	// recommendation and assignment probes. Each entry gets its own budget so a
	// slow entry cannot consume a shared batch deadline and starve the rest.
	ProbeTimeout = 30 * time.Second
	// WriteTimeout bounds a single diagnostic state write after the entry's
	// probes end. It is short on purpose: persistence must still land when the
	// probe deadline already fired.
	WriteTimeout = 10 * time.Second
	// FailWriteTimeout bounds the terminal queue-timeout failure chain, which
	// records the failed todo, plan, placement audit and receipt in sequence.
	FailWriteTimeout = 30 * time.Second
)

// ProbeContext returns an independent bounded context for one entry's probes.
// It is rooted at the sweep's long-lived context, not at a shared batch deadline,
// so an earlier entry's timeout never cancels a later entry.
func ProbeContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, ProbeTimeout)
}

// WriteContext detaches a state write from the probe context's deadline and
// cancellation and applies its own bounded timeout. A probe that ran out of
// time therefore cannot make the queue diagnostic or terminal failure write
// fail with DeadlineExceeded.
func WriteContext(parent context.Context) (context.Context, context.CancelFunc) {
	return writeContext(parent, WriteTimeout)
}

// FailWriteContext detaches the terminal failure chain from the probe context
// and gives it the longer FailWriteTimeout budget.
func FailWriteContext(parent context.Context) (context.Context, context.CancelFunc) {
	return writeContext(parent, FailWriteTimeout)
}

func writeContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), timeout)
}

// WithWriteContext runs write under a detached, bounded context and cancels it
// when write returns. It keeps each persistence call independent of the probe
// context that produced the state being recorded.
func WithWriteContext(parent context.Context, write func(context.Context)) {
	ctx, cancel := WriteContext(parent)
	defer cancel()
	write(ctx)
}

// WithFailWriteContext runs the terminal failure chain under the longer,
// detached failure write context.
func WithFailWriteContext(parent context.Context, write func(context.Context)) {
	ctx, cancel := FailWriteContext(parent)
	defer cancel()
	write(ctx)
}

// ClampWake folds a candidate next-wake delay into current: negative delays
// become zero and the earlier of the two wins. It keeps the batch sweep's wake
// bookkeeping in the placement component.
func ClampWake(current, candidate time.Duration) time.Duration {
	if current < 0 {
		current = 0
	}
	if candidate < 0 {
		candidate = 0
	}
	if candidate < current {
		return candidate
	}
	return current
}

type assignBudgetKey struct{}

type assignBudgetState struct {
	parent context.Context
	budget time.Duration
}

// AssignBudgetContext bounds one placement assignment's RPC probes while retaining the
// parent request context for the final CAS commit.
func AssignBudgetContext(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc, time.Duration) {
	if state, ok := ctx.Value(assignBudgetKey{}).(assignBudgetState); ok {
		return ctx, func() {}, state.budget
	}
	bounded, cancel := context.WithTimeout(ctx, budget)
	state := assignBudgetState{parent: ctx, budget: budget}
	return context.WithValue(bounded, assignBudgetKey{}, state), cancel, budget
}

// AssignRequestContext recovers the unbounded request context captured by AssignBudgetContext.
func AssignRequestContext(ctx context.Context) context.Context {
	if state, ok := ctx.Value(assignBudgetKey{}).(assignBudgetState); ok {
		return state.parent
	}
	return ctx
}

// ClampDeferTime normalizes a scheduler defer timestamp into [now+minWait, now+maxWait],
// defaulting to now+defaultWait when nextAt is zero.
func ClampDeferTime(now, nextAt time.Time, minWait, maxWait, defaultWait time.Duration) time.Time {
	if nextAt.IsZero() {
		return now.Add(defaultWait)
	}
	nextAt = nextAt.UTC()
	if minAt := now.Add(minWait); nextAt.Before(minAt) {
		return minAt
	}
	if maxAt := now.Add(maxWait); nextAt.After(maxAt) {
		return maxAt
	}
	return nextAt
}

// CloneConstraints returns a defensive copy of in so placement responses never alias live plan slices.
func CloneConstraints(in *assistantwire.PlacementConstraints) *assistantwire.PlacementConstraints {
	if in == nil {
		return nil
	}
	cp := *in
	cp.Capabilities = slices.Clone(cp.Capabilities)
	cp.CandidateMachines = slices.Clone(cp.CandidateMachines)
	cp.RequiredCLIs = slices.Clone(cp.RequiredCLIs)
	return &cp
}

// ResolvePendingBatchMetadata extracts normalized (version, batchID, batchSize, batchIdx, fallbackAt, lastReason)
// from an optional placement wait record.
func ResolvePendingBatchMetadata(planID string, nextAt time.Time, version int, batchID string, batchSize, batchIdx int, fallbackAt time.Time, lastReason string, hasWait bool) (int, string, int, int, time.Time, string) {
	if !hasWait {
		return 1, planID, 1, 0, nextAt, ""
	}
	if version <= 0 {
		version = 1
	}
	if batchID == "" {
		batchID = planID
	}
	if batchSize <= 0 {
		batchSize = 1
	}
	if fallbackAt.IsZero() {
		fallbackAt = nextAt
	}
	return version, batchID, batchSize, batchIdx, fallbackAt, lastReason
}

// IsContextTimeout reports whether ctx has ended or err wraps a context deadline/cancellation error.
func IsContextTimeout(ctx context.Context, err error) bool {
	return (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// DecodeStrictJSON decodes a size-limited JSON request body while rejecting unknown fields.
func DecodeStrictJSON(w http.ResponseWriter, body io.ReadCloser, limit int64, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(w, body, limit))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

// DefaultAssignAuditReason returns raw when non-empty, else an extension- or explicit-assignment audit line.
func DefaultAssignAuditReason(raw string, fromExt bool, extID string) string {
	if raw != "" {
		return raw
	}
	if fromExt {
		return "assigned by " + extID
	}
	return "assigned explicitly"
}

// BuildPendingTask assembles the wire representation of one queued pending-placement task.
func BuildPendingTask(
	planID, todoID, role string,
	readonly bool,
	launcher, tier, host, cwdHint, machinePolicy string,
	constraints *assistantwire.PlacementConstraints,
	attempt int,
	queuedAt, nextAt time.Time,
	version int,
	batchID string,
	batchSize, batchIdx int,
	fallbackAt time.Time,
	lastReason string,
	hasWait bool,
) assistantwire.PlacementPendingTask {
	ver, resolvedBatchID, resolvedBatchSize, resolvedBatchIdx, resolvedFallbackAt, resolvedReason :=
		ResolvePendingBatchMetadata(planID, nextAt, version, batchID, batchSize, batchIdx, fallbackAt, lastReason, hasWait)
	return assistantwire.PlacementPendingTask{
		PlanID:               assistantwire.PlanID(planID),
		TodoID:               wireids.TodoID(todoID),
		Version:              ver,
		Role:                 assistantwire.PlacementTaskRole(role),
		Readonly:             readonly,
		Launcher:             launcher,
		Tier:                 tier,
		Host:                 host,
		CwdHint:              cwdHint,
		MachinePolicy:        machinePolicy,
		PlacementConstraints: CloneConstraints(constraints),
		BatchID:              assistantwire.BatchID(resolvedBatchID),
		BatchSize:            resolvedBatchSize,
		BatchIndex:           resolvedBatchIdx,
		Attempt:              attempt,
		QueuedAt:             queuedAt,
		FallbackAt:           resolvedFallbackAt,
		LastReason:           resolvedReason,
	}
}

// InheritResourceLock carries prevLock onto pc when pc has no explicit ResourceLock.
func InheritResourceLock(prevLock string, pc *assistantwire.PlacementConstraints) *assistantwire.PlacementConstraints {
	if prevLock == "" {
		return pc
	}
	if pc == nil {
		return &assistantwire.PlacementConstraints{ResourceLock: prevLock}
	}
	if pc.ResourceLock != "" {
		return pc
	}
	cp := *pc
	cp.ResourceLock = prevLock
	return &cp
}

// CASErrorDetail maps a pending-placement CAS rejection to its HTTP status, code, message, and extra payload.
func CASErrorDetail(casResult string, expectedVersion, currentVersion int, currentMachine string) (int, string, error, map[string]any) {
	switch casResult {
	case "version_mismatch":
		return http.StatusConflict, "placement_version_mismatch",
			fmt.Errorf("placement version mismatch: got %d, current is %d", expectedVersion, currentVersion),
			map[string]any{"current_version": currentVersion}
	case "already_assigned":
		return http.StatusConflict, "placement_conflict",
			errors.New("task is no longer waiting for placement"),
			map[string]any{"machine": currentMachine}
	default:
		return http.StatusNotFound, "placement_not_found",
			errors.New("pending placement task not found"), nil
	}
}

// CheckCandidateWorkspaceLocal checks local-only workspace compatibility on d (scratch/space support,
// home expansion for ~ paths, and assistant-workspace exclusion) and returns the expanded dir or failure key.
func CheckCandidateWorkspaceLocal(cwd string, scratchOrSpace bool, d assistantwire.Device, isAssistantWorkspace func(assistantwire.Device, string) bool) (string, string) {
	if scratchOrSpace {
		if !d.ScratchWorkspace && !d.SpaceWorkspace {
			return "", "scratch_unsupported"
		}
		return "", ""
	}
	if strings.HasPrefix(cwd, "~") && d.Home == "" {
		return "", "directory_unknown"
	}
	dir := proto.ExpandHome(cwd, d.Home)
	if isAssistantWorkspace != nil && isAssistantWorkspace(d, dir) {
		return "", "assistant_workspace"
	}
	return dir, ""
}

// CheckRerouteWorkspaceLocal runs the local workspace checks shared by task rerouting (space host pinning, scratch
// workspace support, empty/backend bypass, ~ home expansion, and assistant-workspace exclusion). It returns
// (expandedCwd, needDirProbe, failKey).
func CheckRerouteWorkspaceLocal(space, scratch, backend bool, cwd string, alt assistantwire.Device, rehomed func() string, isAssistantWorkspace func(assistantwire.Device, string) bool) (string, bool, string) {
	if space {
		return "", false, "space_host_fixed"
	}
	if scratch {
		if !alt.ScratchWorkspace {
			return "", false, "scratch_unsupported"
		}
		return "", false, ""
	}
	if cwd == "" || backend {
		return "", false, ""
	}
	expanded, failKey := CheckCandidateWorkspaceLocal(rehomed(), false, alt, isAssistantWorkspace)
	if failKey != "" {
		return "", false, failKey
	}
	return expanded, true, ""
}

// InFlightSet serializes per-key background fallback executions without holding a broader scheduler lock.
type InFlightSet struct {
	mu   sync.Mutex
	busy map[string]bool
}

// Acquire marks key busy and returns a release closure, or returns (nil, false) if key is already active.
func (f *InFlightSet) Acquire(key string) (func(), bool) {
	f.mu.Lock()
	if f.busy == nil {
		f.busy = map[string]bool{}
	}
	if f.busy[key] {
		f.mu.Unlock()
		return nil, false
	}
	f.busy[key] = true
	f.mu.Unlock()
	return func() {
		f.mu.Lock()
		delete(f.busy, key)
		f.mu.Unlock()
	}, true
}

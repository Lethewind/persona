package mcpdedup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultRetention is how long completed mcp.call receipts remain cached before expiry and cleanup.
	DefaultRetention = 24 * time.Hour
	// DefaultLateFinishGrace is how long a retry waits for a previous manager slot to finalize a receipt that
	// RecoverMCPCallOps marked unknown at startup (matching hub client_ops's 30 s grace).
	DefaultLateFinishGrace = 30 * time.Second
	// DefaultDetachGrace is how long an in-flight local execution continues after its last active caller disconnects
	// so a reconnect retry carrying the same op_id can seamlessly observe its completion instead of forcing unknown.
	DefaultDetachGrace = 30 * time.Second
	// DefaultPollInterval is how often a cross-process waiter polls the durable store for an in-flight outcome.
	DefaultPollInterval = 100 * time.Millisecond
	// DefaultWaitTimeout bounds how long a cross-process waiter polls a remote pending/recovering receipt.
	DefaultWaitTimeout = 30 * time.Second
	// DefaultPersistTimeout bounds detached writes of final/released receipt state after execution finishes.
	DefaultPersistTimeout = 5 * time.Second
	// DefaultCleanupInterval is how often the background cleanup loop removes expired durable receipts.
	DefaultCleanupInterval = time.Hour

	maxClaimAttempts = 4
)

// Store is the durable backing store for mcp.call receipts (*db.DB implements it directly).
type Store interface {
	BeginMCPCallOp(ctx context.Context, op db.MCPCallOp) (*db.MCPCallOp, bool, error)
	MCPCallOp(ctx context.Context, machineID, sessionID, opID string) (*db.MCPCallOp, error)
	FinishMCPCallOp(ctx context.Context, machineID, sessionID, opID, state string, result json.RawMessage) error
	ForgetMCPCallOp(ctx context.Context, machineID, sessionID, opID string) error
	DeleteExpiredMCPCallOp(ctx context.Context, machineID, sessionID, opID string, before time.Time) (bool, error)
	RecoverMCPCallOps(ctx context.Context) error
	CleanupMCPCallOps(ctx context.Context, before time.Time) error
}

// StoreOf extracts a durable Store from any store value (such as *db.DB), returning nil when absent.
func StoreOf(st any) Store {
	s, _ := st.(Store)
	return s
}

// Outcome classifies the result of executing one mcp.call tool invocation. All fields are unexported.
type Outcome struct {
	result    proto.ToolResult
	err       error
	retryable bool
	uncertain bool
	external  bool // the result is third-party content (ExternalData)
}

// Done constructs a terminal Outcome whose ToolResult is cached as done (when !IsError) or failed (when IsError).
func Done(res proto.ToolResult) Outcome {
	return Outcome{result: res}
}

// Retryable constructs an Outcome for a transient pre-execution failure where no side effect ran; the receipt is
// released (forgotten) so a retry with the same op_id can claim and run cleanly.
func Retryable(res proto.ToolResult, err error) Outcome {
	return Outcome{result: res, err: err, retryable: true}
}

// Uncertain constructs an Outcome where a side effect may already have occurred; the receipt is finalized as unknown
// without caching a fake success or permitting blind double execution.
func Uncertain(res proto.ToolResult, err error) Outcome {
	return Outcome{result: res, err: err, uncertain: true}
}

// ClassifyResult converts a proto.ToolResult into a terminal Done Outcome, except for explicit pre-execution
// retryable ErrorKinds (unavailable, rate_limited, unanswered) which release the receipt for safe retry.
func ClassifyResult(res proto.ToolResult) Outcome {
	if res.IsError {
		switch res.ErrorKind {
		case proto.ToolErrorUnavailable, proto.ToolErrorRateLimited, proto.ToolErrorUnanswered:
			return Retryable(res, nil)
		}
	}
	return Done(res)
}

// Option configures a Deduper constructed with New.
type Option func(*Deduper)

// WithClock overrides the clock used for retention, late-finish grace, and fallback memory timestamps.
func WithClock(now func() time.Time) Option {
	return func(d *Deduper) { d.clock = now }
}

// WithRetention overrides how long completed receipts are kept before expiry.
func WithRetention(ttl time.Duration) Option {
	return func(d *Deduper) { d.retentionTTL = ttl }
}

// WithLateFinishGrace overrides how long a retry waits after startup recovery for a previous slot to finish.
func WithLateFinishGrace(grace time.Duration) Option {
	return func(d *Deduper) { d.lateGrace = grace }
}

// WithDetachGrace overrides how long an in-flight local execution keeps running after all waiters disconnect.
func WithDetachGrace(grace time.Duration) Option {
	return func(d *Deduper) { d.detachGrace = grace }
}

// WithPollInterval overrides how often cross-process waiters poll the durable store.
func WithPollInterval(every time.Duration) Option {
	return func(d *Deduper) { d.pollEvery = every }
}

// WithWaitTimeout overrides the maximum wait for a remote pending or recovering receipt.
func WithWaitTimeout(limit time.Duration) Option {
	return func(d *Deduper) { d.waitLimit = limit }
}

// WithCleanupInterval overrides how often Start runs periodic cleanup of expired receipts.
func WithCleanupInterval(every time.Duration) Option {
	return func(d *Deduper) { d.cleanupEvery = every }
}

// WithLogf installs a logger for best-effort persistence and cleanup warnings.
func WithLogf(logf func(string, ...any)) Option {
	return func(d *Deduper) { d.logFn = logf }
}

// Deduper coordinates in-process single-flight execution and persistent op_id deduplication for mcp.call requests.
// The zero Deduper is ready for immediate use with default timings and a lazy in-memory fallback store.
type Deduper struct {
	clock        func() time.Time
	retentionTTL time.Duration
	lateGrace    time.Duration
	detachGrace  time.Duration
	pollEvery    time.Duration
	waitLimit    time.Duration
	cleanupEvery time.Duration
	logFn        func(string, ...any)

	mu       sync.Mutex
	inflight map[opKey]*flight
	mem      *MemStore
	started  bool
}

// New constructs a Deduper with optional overrides.
func New(opts ...Option) *Deduper {
	d := &Deduper{}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	return d
}

type flight struct {
	digest    string
	done      chan struct{}
	outcome   Outcome
	hasResult bool

	mu          sync.Mutex
	waiters     int
	execCancel  context.CancelFunc
	detachGrace time.Duration
	detachTimer *time.Timer
	detachGen   uint64
	finished    bool
}

func (f *flight) addWaiter() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.finished {
		return false
	}
	f.waiters++
	f.detachGen++
	if f.detachTimer != nil {
		f.detachTimer.Stop()
		f.detachTimer = nil
	}
	return true
}

func (f *flight) releaseWaiter() {
	f.mu.Lock()
	if f.finished || f.waiters <= 0 {
		f.mu.Unlock()
		return
	}
	f.waiters--
	if f.waiters > 0 {
		f.mu.Unlock()
		return
	}
	grace := f.detachGrace
	fn := f.execCancel
	if grace <= 0 {
		f.detachGen++
		if f.detachTimer != nil {
			f.detachTimer.Stop()
			f.detachTimer = nil
		}
		f.mu.Unlock()
		if fn != nil {
			fn()
		}
		return
	}
	if f.detachTimer != nil {
		f.detachTimer.Stop()
	}
	f.detachGen++
	gen := f.detachGen
	f.detachTimer = time.AfterFunc(grace, func() {
		f.mu.Lock()
		if f.detachGen != gen {
			f.mu.Unlock()
			return
		}
		shouldCancel := !f.finished && f.waiters == 0
		cancel := f.execCancel
		f.detachTimer = nil
		f.mu.Unlock()
		if shouldCancel && cancel != nil {
			cancel()
		}
	})
	f.mu.Unlock()
}

func (d *Deduper) now() time.Time {
	if d.clock != nil {
		return d.clock().UTC()
	}
	return time.Now().UTC()
}

func (d *Deduper) retention() time.Duration {
	if d.retentionTTL > 0 {
		return d.retentionTTL
	}
	return DefaultRetention
}

func (d *Deduper) lateFinishGrace() time.Duration {
	if d.lateGrace > 0 {
		return d.lateGrace
	}
	return DefaultLateFinishGrace
}

func (d *Deduper) detachGracePeriod() time.Duration {
	if d.detachGrace > 0 {
		return d.detachGrace
	}
	return DefaultDetachGrace
}

func (d *Deduper) pollInterval() time.Duration {
	if d.pollEvery > 0 {
		return d.pollEvery
	}
	return DefaultPollInterval
}

func (d *Deduper) waitTimeout() time.Duration {
	if d.waitLimit > 0 {
		return d.waitLimit
	}
	return DefaultWaitTimeout
}

func (d *Deduper) cleanupInterval() time.Duration {
	if d.cleanupEvery > 0 {
		return d.cleanupEvery
	}
	return DefaultCleanupInterval
}

func (d *Deduper) logf(format string, args ...any) {
	d.mu.Lock()
	fn := d.logFn
	d.mu.Unlock()
	if fn != nil {
		fn(format, args...)
	}
}

func (d *Deduper) storeOrMem(st Store) Store {
	if st != nil {
		return st
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.mem == nil {
		d.mem = NewMemStore(d.now, DefaultMaxMemoryEntries)
	}
	return d.mem
}

// Start runs one synchronous startup recovery pass (marking pending receipts from a prior process as unknown with
// recovered_at) and starts the periodic TTL cleanup loop until ctx ends. Safe to call multiple times; subsequent calls
// are no-ops.
func (d *Deduper) Start(ctx context.Context, st Store, logf func(string, ...any)) {
	d.mu.Lock()
	if logf != nil && d.logFn == nil {
		d.logFn = logf
	}
	if d.started {
		d.mu.Unlock()
		return
	}
	d.started = true
	d.mu.Unlock()

	if st != nil {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := st.RecoverMCPCallOps(rctx); err != nil && ctx.Err() == nil {
			d.logf("recover mcp.call receipts: %v", err)
		}
		cancel()
	}

	go func() {
		ticker := time.NewTicker(d.cleanupInterval())
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				d.Cleanup(ctx, st)
			}
		}
	}()
}

// Cleanup removes expired non-pending receipts older than the retention window from st (or the fallback memory store).
func (d *Deduper) Cleanup(ctx context.Context, st Store) {
	target := st
	if target == nil {
		d.mu.Lock()
		target = d.mem
		d.mu.Unlock()
		if target == nil {
			return
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := target.CleanupMCPCallOps(cctx, d.now().Add(-d.retention()))
	cancel()
	if err != nil && ctx.Err() == nil {
		d.logf("cleanup mcp.call receipts: %v", err)
	}
}

// Digest computes the deterministic request fingerprint bound to (machine, session, op_id). Transient transport fields
// such as call_id and wait_updates are intentionally excluded so retries over a new connection match the same digest.
func Digest(machine string, req Request) string {
	payload := struct {
		Machine                string `json:"machine"`
		SessionID              string `json:"session_id"`
		Name                   string `json:"name"`
		Args                   any    `json:"args"`
		Assistant              bool   `json:"assistant"`
		Guest                  bool   `json:"guest"`
		VisibilitySessionID    string `json:"visibility_session_id"`
		VisibilityUnattributed bool   `json:"visibility_unattributed"`
		VerifiedEventCaller    bool   `json:"verified_event_caller"`
		VerifiedLaneCaller     bool   `json:"verified_lane_caller,omitempty"`
		CompactScheduleOnce    bool   `json:"compact_schedule_once,omitempty"`
	}{
		Machine:                machine,
		SessionID:              req.sessionID,
		Name:                   req.name,
		Args:                   canonicalArgs(req.args),
		Assistant:              req.assistant,
		Guest:                  req.guest,
		VisibilitySessionID:    req.visibilitySessionID.String(),
		VisibilityUnattributed: req.visibilityUnattributed,
		VerifiedEventCaller:    req.verifiedEventCaller,
		VerifiedLaneCaller:     req.verifiedLaneCaller,
		CompactScheduleOnce:    req.compactScheduleOnce,
	}
	raw, _ := json.Marshal(payload)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func canonicalArgs(raw json.RawMessage) any {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]any{}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var value, extra any
	if dec.Decode(&value) == nil && errors.Is(dec.Decode(&extra), io.EOF) {
		return value
	}
	return string(trimmed)
}

// MayStillFinish reports whether op is a startup-recovered unknown receipt still within the late-finish grace window
// during which the previous manager slot may write its real outcome.
func (d *Deduper) MayStillFinish(op *db.MCPCallOp, now time.Time) bool {
	if op == nil || op.State != db.MCPCallOpUnknown || len(op.Result) > 0 || op.RecoveredAt == nil {
		return false
	}
	return now.UTC().Sub(op.RecoveredAt.UTC()) < d.lateFinishGrace()
}

// Do executes run at most once for a non-empty req.OpID() within (machine, req.SessionID()). Legacy callers that omit
// op_id bypass deduplication and run directly.
func (d *Deduper) Do(
	ctx context.Context,
	st Store,
	machine string,
	req Request,
	run func(context.Context) Outcome,
) (proto.ToolResult, error) {
	opID := strings.TrimSpace(req.opID)
	if opID == "" {
		out := run(ctx)
		return out.result, out.err
	}
	if err := ctx.Err(); err != nil {
		return proto.ToolResult{}, err
	}

	key := opKey{machine: machine, session: req.sessionID, opID: opID}
	digest := Digest(machine, req)
	backing := d.storeOrMem(st)

	// Fast local single-flight: attach to an active in-process execution or become the sole local coordinator.
	d.mu.Lock()
	if existing := d.inflight[key]; existing != nil {
		if existing.digest != digest {
			d.mu.Unlock()
			return conflictResult(), nil
		}
		if existing.addWaiter() {
			d.mu.Unlock()
			return waitFlight(ctx, existing, req)
		}
	}
	execCtx, execCancel := context.WithCancel(context.WithoutCancel(ctx))
	f := &flight{
		digest:      digest,
		done:        make(chan struct{}),
		waiters:     1,
		execCancel:  execCancel,
		detachGrace: d.detachGracePeriod(),
	}
	if d.inflight == nil {
		d.inflight = make(map[opKey]*flight)
	}
	d.inflight[key] = f
	d.mu.Unlock()

	stopAfter := context.AfterFunc(ctx, f.releaseWaiter)
	defer stopAfter()

	claimed := false
	settled := false
	defer func() {
		execCancel()
		if !settled {
			if claimed {
				pctx, pcancel := context.WithTimeout(context.Background(), DefaultPersistTimeout)
				if err := backing.FinishMCPCallOp(pctx, key.machine, key.session, key.opID, db.MCPCallOpUnknown, nil); err != nil {
					d.logf("finalize panicked mcp.call receipt %s: %v", key.opID, err)
				}
				pcancel()
			}
			d.finishFlight(key, f, Outcome{}, false)
		}
	}()

	out := d.coordinate(execCtx, backing, key, digest, &claimed, run)
	settled = true
	d.finishFlight(key, f, out, true)
	if ctx.Err() != nil && execCtx.Err() != nil && out.err == nil && len(out.result.Content) == 0 && !out.result.IsError {
		return proto.ToolResult{}, ctx.Err()
	}
	req.noteExternal(out.external)
	return out.result, out.err
}

func (r Request) noteExternal(external bool) {
	if external && r.external != nil {
		r.external.Store(true)
	}
}

func waitFlight(ctx context.Context, f *flight, req Request) (proto.ToolResult, error) {
	select {
	case <-f.done:
		if !f.hasResult {
			return uncertainResult(), nil
		}
		req.noteExternal(f.outcome.external)
		return f.outcome.result, f.outcome.err
	case <-ctx.Done():
		f.releaseWaiter()
		return proto.ToolResult{}, ctx.Err()
	}
}

func (d *Deduper) finishFlight(key opKey, f *flight, out Outcome, hasResult bool) {
	f.mu.Lock()
	f.finished = true
	f.detachGen++
	if f.detachTimer != nil {
		f.detachTimer.Stop()
		f.detachTimer = nil
	}
	f.mu.Unlock()

	f.outcome = out
	f.hasResult = hasResult

	d.mu.Lock()
	if d.inflight[key] == f {
		delete(d.inflight, key)
	}
	d.mu.Unlock()
	close(f.done)
}

func (d *Deduper) coordinate(
	ctx context.Context,
	st Store,
	key opKey,
	digest string,
	claimedFlag *bool,
	run func(context.Context) Outcome,
) Outcome {
	for attempt := 0; attempt < maxClaimAttempts; attempt++ {
		if ctx.Err() != nil {
			return Outcome{err: ctx.Err()}
		}
		stored, claimed, err := st.BeginMCPCallOp(ctx, db.MCPCallOp{
			MachineID: key.machine,
			SessionID: key.session,
			OpID:      key.opID,
			Digest:    digest,
		})
		if err != nil {
			if ctx.Err() != nil {
				return Outcome{err: ctx.Err()}
			}
			return Retryable(receiptUnavailableResult(err), nil)
		}
		if claimed {
			*claimedFlag = true
			return d.executeAndPersist(ctx, st, key, run)
		}
		if stored == nil {
			// Concurrent ForgetMCPCallOp removed the row between INSERT and SELECT: re-claim cleanly.
			continue
		}
		if stored.Digest != digest {
			return Done(conflictResult())
		}
		if d.isExpired(stored) {
			deleted, err := st.DeleteExpiredMCPCallOp(ctx, key.machine, key.session, key.opID, d.now().Add(-d.retention()))
			if err != nil {
				if ctx.Err() != nil {
					return Outcome{err: ctx.Err()}
				}
				return Retryable(receiptUnavailableResult(err), nil)
			}
			if deleted {
				continue
			}
			// Another caller already reclaimed or deleted it; re-check once on the next iteration.
			continue
		}
		out, retryClaim := d.resolveExisting(ctx, st, key, digest, stored)
		if retryClaim {
			continue
		}
		return out
	}
	return Retryable(receiptUnavailableResult(errors.New("operation claim contended")), nil)
}

func (d *Deduper) isExpired(op *db.MCPCallOp) bool {
	if op == nil || op.State == db.MCPCallOpPending || op.CreatedAt.IsZero() {
		return false
	}
	return !d.now().Before(op.CreatedAt.UTC().Add(d.retention()))
}

type privateReceiptKey struct{}

type externalDataKey struct{}

// ExternalData notes that the operation run under ctx hands its caller third-party content: the result of a tool
// declaring external_data, which taints the turn it reaches. The operation's receipt keeps the note, so a replay of it
// taints its turn too (Request.ExternalData) though the tool is no longer offered by then.
func ExternalData(ctx context.Context) {
	if external, ok := ctx.Value(externalDataKey{}).(*atomic.Bool); ok {
		external.Store(true)
	}
}

// storedReceipt is a receipt's result as mcp_call_ops keeps it: the tool result, and whether it is third-party content
// (ExternalData). A manager before taints_turn reads the tool result alone.
type storedReceipt struct {
	proto.ToolResult
	TaintsTurn bool `json:"taints_turn,omitempty"`
}

// PrivateReceipt keeps a successful operation id spent, but never persists a
// result whose visibility depends on a live grant. A retry needs a fresh read.
func PrivateReceipt(ctx context.Context) {
	if private, ok := ctx.Value(privateReceiptKey{}).(*atomic.Bool); ok {
		private.Store(true)
	}
}

func (d *Deduper) executeAndPersist(
	ctx context.Context,
	st Store,
	key opKey,
	run func(context.Context) Outcome,
) Outcome {
	var private, external atomic.Bool
	out := run(context.WithValue(context.WithValue(ctx, privateReceiptKey{}, &private), externalDataKey{}, &external))
	out.external = external.Load()
	receipt := storedReceipt{out.result, out.external}
	if private.Load() {
		receipt = storedReceipt{ToolResult: proto.TextResult("This read requires a fresh request. Check your task access and call the tool again.", true)}
	}

	// Persist outcome on a detached context so a caller disconnect after execution cannot drop the receipt.
	pctx, pcancel := context.WithTimeout(context.Background(), DefaultPersistTimeout)
	defer pcancel()

	switch {
	case !out.retryable && !out.uncertain && out.err == nil && !out.result.IsError:
		raw, err := json.Marshal(receipt)
		if err != nil {
			d.logf("marshal mcp.call receipt %s: %v", key.opID, err)
			_ = st.FinishMCPCallOp(pctx, key.machine, key.session, key.opID, db.MCPCallOpUnknown, nil)
			return out
		}
		if err := st.FinishMCPCallOp(pctx, key.machine, key.session, key.opID, db.MCPCallOpDone, raw); err != nil {
			d.logf("finish mcp.call receipt %s: %v", key.opID, err)
		}
		return out

	case out.retryable:
		if err := st.ForgetMCPCallOp(pctx, key.machine, key.session, key.opID); err != nil {
			d.logf("forget retryable mcp.call receipt %s: %v", key.opID, err)
		}
		return out

	case out.uncertain || out.err != nil || (ctx.Err() != nil && out.result.IsError):
		if err := st.FinishMCPCallOp(pctx, key.machine, key.session, key.opID, db.MCPCallOpUnknown, nil); err != nil {
			d.logf("finish uncertain mcp.call receipt %s: %v", key.opID, err)
		}
		if out.err == nil && len(out.result.Content) == 0 {
			out.result = uncertainResult()
		}
		return out

	default:
		// Deterministic terminal tool error (IsError == true, err == nil, caller did not cancel).
		raw, err := json.Marshal(receipt)
		if err != nil {
			d.logf("marshal failed mcp.call receipt %s: %v", key.opID, err)
			_ = st.FinishMCPCallOp(pctx, key.machine, key.session, key.opID, db.MCPCallOpUnknown, nil)
			return out
		}
		if err := st.FinishMCPCallOp(pctx, key.machine, key.session, key.opID, db.MCPCallOpFailed, raw); err != nil {
			d.logf("finish failed mcp.call receipt %s: %v", key.opID, err)
		}
		return out
	}
}

func (d *Deduper) resolveExisting(
	ctx context.Context,
	st Store,
	key opKey,
	digest string,
	op *db.MCPCallOp,
) (out Outcome, retryClaim bool) {
	waitCtx, cancel := context.WithTimeout(ctx, d.waitTimeout())
	defer cancel()
	ticker := time.NewTicker(d.pollInterval())
	defer ticker.Stop()

	for {
		if op.Digest != digest {
			return Done(conflictResult()), false
		}
		switch op.State {
		case db.MCPCallOpDone, db.MCPCallOpFailed:
			res, ok := decodeToolResult(op.Result)
			if !ok {
				return Uncertain(uncertainResult(), nil), false
			}
			return Outcome{result: res.ToolResult, external: res.TaintsTurn}, false
		case db.MCPCallOpUnknown:
			if !d.MayStillFinish(op, d.now()) {
				return Uncertain(uncertainResult(), nil), false
			}
		case db.MCPCallOpPending:
			// Wait for the other executor (another slot/process) to finalize or forget the receipt.
		default:
			return Uncertain(uncertainResult(), nil), false
		}

		select {
		case <-waitCtx.Done():
			if ctx.Err() != nil {
				return Outcome{err: ctx.Err()}, false
			}
			return Uncertain(inFlightTimeoutResult(), nil), false
		case <-ticker.C:
			fresh, err := st.MCPCallOp(waitCtx, key.machine, key.session, key.opID)
			if waitCtx.Err() != nil {
				if ctx.Err() != nil {
					return Outcome{err: ctx.Err()}, false
				}
				return Uncertain(inFlightTimeoutResult(), nil), false
			}
			if err != nil {
				return Retryable(receiptUnavailableResult(err), nil), false
			}
			if fresh == nil {
				// The previous executor hit a retryable failure and forgot the receipt: let caller claim it.
				return Outcome{}, true
			}
			op = fresh
		}
	}
}

func decodeToolResult(raw json.RawMessage) (storedReceipt, bool) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return storedReceipt{}, false
	}
	var res storedReceipt
	if err := json.Unmarshal(raw, &res); err != nil {
		return storedReceipt{}, false
	}
	return res, true
}

func conflictResult() proto.ToolResult {
	return proto.TextResult("mcp.call op_id already used for a different request", true)
}

func uncertainResult() proto.ToolResult {
	return proto.TextResult("mcp.call operation outcome is unknown after interruption; check its effect before retrying with a new op_id", true)
}

func inFlightTimeoutResult() proto.ToolResult {
	return proto.TextResult("mcp.call operation is still running under this op_id; check its effect before retrying", true)
}

func receiptUnavailableResult(err error) proto.ToolResult {
	res := proto.TextResult(fmt.Sprintf("mcp.call operation receipt unavailable: %v", err), true)
	res.ErrorKind = proto.ToolErrorUnavailable
	return res
}

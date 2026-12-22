package startops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	// DefaultRetention matches hub client_ops's 30-day retention window so a retry within the hub receipt lifetime
	// always reconciles to the original started conversation.
	DefaultRetention = 30 * 24 * time.Hour
	// DefaultLateFinishGrace matches hub client_ops's 30 s grace window for a draining manager slot to finalize a
	// receipt marked unknown by RecoverAssistantStartOps at startup.
	DefaultLateFinishGrace = 30 * time.Second
	// DefaultPollInterval is how often a cross-process waiter polls the durable store for an in-flight outcome.
	DefaultPollInterval = 100 * time.Millisecond
	// DefaultWaitTimeout bounds how long a cross-process waiter polls a remote pending or recovering receipt.
	DefaultWaitTimeout = 30 * time.Second
	// DefaultExecTimeout bounds a detached conversation start when no explicit limit is passed.
	DefaultExecTimeout = 110 * time.Second
	// DefaultPersistTimeout bounds detached writes of final/released receipt state after execution finishes.
	DefaultPersistTimeout = 5 * time.Second
	// DefaultCleanupInterval is how often the background cleanup loop removes expired durable receipts.
	DefaultCleanupInterval = 24 * time.Hour

	maxClaimAttempts    = 4
	codeOpIDReused      = "op_id_reused"
	codeSendInDoubt     = "send_in_doubt"
	codeReceiptTempFail = "start_receipt_unavailable"
)

// Store is the durable backing store for conversation-start receipts (*db.DB implements it directly).
type Store interface {
	BeginAssistantStartOp(ctx context.Context, op db.AssistantStartOp) (*db.AssistantStartOp, bool, error)
	AssistantStartOp(ctx context.Context, opID proto.StartOpID) (*db.AssistantStartOp, error)
	BindAssistantStartTarget(ctx context.Context, opID proto.StartOpID, machine wireids.MachineID) (bool, error)
	FinishAssistantStartOp(ctx context.Context, opID proto.StartOpID, state db.AssistantStartOpState, result []byte) error
	ReconcileAssistantStartOp(ctx context.Context, opID proto.StartOpID, machine wireids.MachineID, result []byte) error
	ForgetAssistantStartOp(ctx context.Context, opID proto.StartOpID) error
	DeleteExpiredAssistantStartOp(ctx context.Context, opID proto.StartOpID, before time.Time) (bool, error)
	RecoverAssistantStartOps(ctx context.Context) error
	CleanupAssistantStartOps(ctx context.Context, before time.Time) error
}

// StoreOf extracts a durable Store from any store value (such as *db.DB), returning nil when absent.
func StoreOf(st any) Store {
	s, _ := st.(Store)
	return s
}

// outcomeDisposition is what becomes of a start's receipt: one of the four values below, a closed set rather than a
// named integer. The zero value, an Outcome nobody classified, is handled as unknown, so it never leads to a second
// start.
type outcomeDisposition struct{ name string }

var (
	dispositionDone      = outcomeDisposition{"done"}
	dispositionFailed    = outcomeDisposition{"failed"}
	dispositionRetryable = outcomeDisposition{"retryable"}
	dispositionUnknown   = outcomeDisposition{"unknown"}
)

// Outcome classifies the HTTP response of one conversation-start attempt. All fields are unexported.
type Outcome struct {
	status      int
	body        []byte
	disposition outcomeDisposition
}

// Done constructs a successful 2xx start Outcome persisted as done and replayed verbatim on retry.
func Done(status int, body []byte) Outcome {
	if status == 0 {
		status = http.StatusOK
	}
	return Outcome{status: status, body: bytes.Clone(body), disposition: dispositionDone}
}

// Failed constructs a definite non-retryable refusal Outcome persisted as failed and replayed verbatim on retry.
func Failed(status int, body []byte) Outcome {
	return Outcome{status: status, body: bytes.Clone(body), disposition: dispositionFailed}
}

// Retryable constructs a confirmed pre-start transient failure Outcome whose receipt is forgotten so retry runs again.
func Retryable(status int, body []byte) Outcome {
	return Outcome{status: status, body: bytes.Clone(body), disposition: dispositionRetryable}
}

// Unknown constructs an uncertain Outcome persisted as unknown so no second conversation is started blindly.
func Unknown(status int, body []byte) Outcome {
	return Outcome{status: status, body: bytes.Clone(body), disposition: dispositionUnknown}
}

// storedResult keeps the exact HTTP status and raw response bytes as a JSON object (satisfying jsonb_typeof = object).
type storedResult struct {
	Status int    `json:"status"`
	Body   []byte `json:"body,omitempty"`
}

// Option configures a Deduper constructed with New.
type Option func(*Deduper)

// WithClock overrides the clock used for retention and late-finish grace.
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

// Deduper coordinates in-process detached single-flight execution and durable op_id deduplication for conversation
// starts. The zero Deduper is ready for immediate use with default timings.
type Deduper struct {
	clock        func() time.Time
	retentionTTL time.Duration
	lateGrace    time.Duration
	pollEvery    time.Duration
	waitLimit    time.Duration
	cleanupEvery time.Duration
	logFn        func(string, ...any)

	mu       sync.Mutex
	inflight map[proto.StartOpID]*flight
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
	caller    string
	digest    string
	done      chan struct{}
	outcome   Outcome
	hasResult bool
	// waiters are the requests waiting on this attempt besides its own (tests watch it).
	waiters atomic.Int32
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

// Start runs one synchronous startup recovery pass (marking pending receipts from a prior process as unknown with
// recovered_at) and starts the periodic TTL cleanup loop until ctx ends. Safe to call multiple times.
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
		if err := st.RecoverAssistantStartOps(rctx); err != nil && ctx.Err() == nil {
			d.logf("recover assistant start receipts: %v", err)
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

// Cleanup removes expired non-pending receipts older than the retention window.
func (d *Deduper) Cleanup(ctx context.Context, st Store) {
	if st == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	err := st.CleanupAssistantStartOps(cctx, d.now().Add(-d.retention()))
	cancel()
	if err != nil && ctx.Err() == nil {
		d.logf("clean assistant start receipts: %v", err)
	}
}

// MayStillFinish reports whether op was marked unknown by RecoverAssistantStartOps recently enough that a previous
// manager slot draining behind the hub edge may still write its final outcome.
func (d *Deduper) MayStillFinish(op *db.AssistantStartOp, now time.Time) bool {
	if op == nil || op.State != db.AssistantStartOpUnknown || len(op.Result) > 0 || op.RecoveredAt.IsZero() {
		return false
	}
	return now.Sub(op.RecoveredAt) < d.lateFinishGrace()
}

// ServeStart serves POST /api/v1/assistant/conversations with op_id deduplication whenever X-Persona-Op-Id is set.
// Without X-Persona-Op-Id, run executes directly with an empty opID. Optional reconcile functions (at most one) are
// invoked when a retry encounters a settled unknown receipt (for example querying node start.status(op_id)) and may
// return (Done(...), true) to promote the receipt to done or (Unknown(0, nil), true) when the start is still pending.
func (d *Deduper) ServeStart(
	ctx context.Context,
	st Store,
	w http.ResponseWriter,
	r *http.Request,
	payloadForDigest any,
	execLimit time.Duration,
	run func(execCtx context.Context, lang i18n.Lang, opID proto.StartOpID) Outcome,
	reconcile ...func(ctx context.Context, lang i18n.Lang, opID proto.StartOpID, target wireids.MachineID) (Outcome, bool),
) {
	lang := i18n.OfWriter(w)
	rawOp := strings.TrimSpace(r.Header.Get(OpIDHeader))
	if rawOp == "" {
		out := run(ctx, lang, "")
		writeOutcome(w, out)
		return
	}
	opID, ok := NormalizeOpID(rawOp)
	if !ok {
		apierr.Write(w, http.StatusBadRequest, errors.New("operation id must be a UUID"))
		return
	}
	digest, err := Digest(payloadForDigest)
	if err != nil {
		apierr.Call(w, err)
		return
	}
	caller := CallerOf(r)
	var recFn reconcileFunc
	if len(reconcile) > 0 && reconcile[0] != nil {
		fn := reconcile[0]
		recFn = func(rctx context.Context, target wireids.MachineID) (Outcome, bool) {
			return fn(rctx, lang, opID, target)
		}
	}
	out, err := d.Do(ctx, st, lang, opID, caller, digest, execLimit, func(execCtx context.Context) Outcome {
		return run(execCtx, lang, opID)
	}, recFn)
	if err != nil {
		writeOutcome(w, inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt))
		return
	}
	writeOutcome(w, out)
}

func writeOutcome(w http.ResponseWriter, out Outcome) {
	status := out.status
	if status == 0 {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(out.body)
}

type reconcileFunc func(context.Context, wireids.MachineID) (Outcome, bool)

// Do executes run at most once for opID within the retention window, detaching run's execution from caller context
// cancellation so a hub-manager bus drop still lets the start finish and persist its receipt for retry reconciliation.
func (d *Deduper) Do(
	ctx context.Context,
	st Store,
	lang i18n.Lang,
	opID proto.StartOpID,
	caller string,
	digest string,
	execLimit time.Duration,
	run func(execCtx context.Context) Outcome,
	reconcile reconcileFunc,
) (Outcome, error) {
	return d.do(ctx, st, lang, opID, caller, digest, execLimit, run, true, reconcile)
}

// do is Do. settleJoined: a request that joined another's attempt which then ended in doubt settles it once more
// itself (Do's own call), as a later retry would; the second time round it hands on what it gets.
func (d *Deduper) do(
	ctx context.Context,
	st Store,
	lang i18n.Lang,
	opID proto.StartOpID,
	caller string,
	digest string,
	execLimit time.Duration,
	run func(execCtx context.Context) Outcome,
	settleJoined bool,
	reconcile reconcileFunc,
) (Outcome, error) {
	if execLimit <= 0 {
		execLimit = DefaultExecTimeout
	}
	if st == nil {
		return receiptUnavailableOutcome(lang, errors.New("assistant start receipt store unavailable")), nil
	}
	if err := ctx.Err(); err != nil {
		return Outcome{}, err
	}

	d.mu.Lock()
	if existing := d.inflight[opID]; existing != nil {
		if existing.caller != caller || existing.digest != digest {
			d.mu.Unlock()
			return conflictOutcome(lang), nil
		}
		existing.waiters.Add(1)
		d.mu.Unlock()
		out, err := waitFlight(ctx, lang, existing)
		if err != nil || !settleJoined || (existing.hasResult && existing.outcome.disposition != dispositionUnknown) {
			return out, err
		}
		// The attempt this request joined ended in doubt (cut off mid-start, #26662): its receipt is recorded unknown by
		// now, so going round again reconciles through it (start.status) and never runs the start a second time. A
		// definite outcome (done, failed, retryable) is handed on as it is.
		return d.do(ctx, st, lang, opID, caller, digest, execLimit, run, false, reconcile)
	}
	f := &flight{
		caller: caller,
		digest: digest,
		done:   make(chan struct{}),
	}
	if d.inflight == nil {
		d.inflight = make(map[proto.StartOpID]*flight)
	}
	d.inflight[opID] = f
	d.mu.Unlock()

	execCtx, execCancel := context.WithTimeout(context.WithoutCancel(ctx), execLimit)
	go func() {
		defer execCancel()
		claimed := false
		settled := false
		// A run that does not return (a panic in the start it does not own) still leaves its receipt unknown and answers
		// its waiters "in doubt" before the panic goes on and ends the manager, as a panic in a start always did; the
		// next manager's RecoverAssistantStartOps covers a receipt this could not write. Not recovered here: a defect
		// is never swallowed outside the listed sites (archguard recover_sites.txt).
		defer func() {
			if !settled {
				if claimed {
					pctx, pcancel := context.WithTimeout(context.Background(), DefaultPersistTimeout)
					if err := st.FinishAssistantStartOp(pctx, opID, db.AssistantStartOpUnknown, nil); err != nil {
						d.logf("finalize abandoned assistant start receipt %s: %v", opID, err)
					}
					pcancel()
				}
				d.finishFlight(opID, f, Outcome{}, false)
			}
		}()
		out := d.coordinate(execCtx, st, lang, opID, caller, digest, &claimed, run, reconcile)
		settled = true
		d.finishFlight(opID, f, out, true)
	}()

	return waitFlight(ctx, lang, f)
}

func waitFlight(ctx context.Context, lang i18n.Lang, f *flight) (Outcome, error) {
	select {
	case <-f.done:
		if !f.hasResult {
			return inDoubtOutcome(lang, codeSendInDoubt), nil
		}
		return f.outcome, nil
	case <-ctx.Done():
		return Outcome{}, ctx.Err()
	}
}

func (d *Deduper) finishFlight(opID proto.StartOpID, f *flight, out Outcome, hasResult bool) {
	f.outcome = out
	f.hasResult = hasResult
	d.mu.Lock()
	if d.inflight[opID] == f {
		delete(d.inflight, opID)
	}
	d.mu.Unlock()
	close(f.done)
}

func (d *Deduper) coordinate(
	ctx context.Context,
	st Store,
	lang i18n.Lang,
	opID proto.StartOpID,
	caller string,
	digest string,
	claimedFlag *bool,
	run func(context.Context) Outcome,
	reconcile reconcileFunc,
) Outcome {
	for attempt := 0; attempt < maxClaimAttempts; attempt++ {
		if ctx.Err() != nil {
			return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt)
		}
		stored, claimed, err := st.BeginAssistantStartOp(ctx, db.AssistantStartOp{
			OpID:   opID,
			Caller: caller,
			Digest: digest,
		})
		if err != nil {
			if ctx.Err() != nil {
				return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt)
			}
			return receiptUnavailableOutcome(lang, err)
		}
		if claimed {
			*claimedFlag = true
			return d.executeAndPersist(ctx, st, opID, run)
		}
		if stored == nil {
			// Concurrent ForgetAssistantStartOp removed the row between INSERT and SELECT: re-claim cleanly.
			continue
		}
		if stored.Caller != caller || stored.Digest != digest {
			return conflictOutcome(lang)
		}
		if d.isExpired(stored) {
			deleted, err := st.DeleteExpiredAssistantStartOp(ctx, opID, d.now().Add(-d.retention()))
			if err != nil {
				if ctx.Err() != nil {
					return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt)
				}
				return receiptUnavailableOutcome(lang, err)
			}
			if deleted {
				continue
			}
			continue
		}
		out, retryClaim := d.resolveExisting(ctx, st, lang, opID, caller, digest, stored, reconcile)
		if retryClaim {
			continue
		}
		return out
	}
	return receiptUnavailableOutcome(lang, errors.New("operation claim contended"))
}

func (d *Deduper) isExpired(op *db.AssistantStartOp) bool {
	if op == nil || op.State == db.AssistantStartOpPending || op.CreatedAt.IsZero() {
		return false
	}
	return !d.now().Before(op.CreatedAt.UTC().Add(d.retention()))
}

func (d *Deduper) executeAndPersist(
	ctx context.Context,
	st Store,
	opID proto.StartOpID,
	run func(context.Context) Outcome,
) Outcome {
	out := run(ctx)

	// Persist outcome on a detached context so a caller disconnect after execution cannot drop the receipt.
	pctx, pcancel := context.WithTimeout(context.Background(), DefaultPersistTimeout)
	defer pcancel()

	switch out.disposition {
	case dispositionDone:
		raw, err := json.Marshal(storedResult{Status: out.status, Body: out.body})
		if err != nil {
			d.logf("marshal assistant start receipt %s: %v", opID, err)
			_ = st.FinishAssistantStartOp(pctx, opID, db.AssistantStartOpUnknown, nil)
			return out
		}
		if err := st.FinishAssistantStartOp(pctx, opID, db.AssistantStartOpDone, raw); err != nil {
			d.logf("finish assistant start receipt %s: %v", opID, err)
		}
		return out

	case dispositionRetryable:
		if err := st.ForgetAssistantStartOp(pctx, opID); err != nil {
			d.logf("forget retryable assistant start receipt %s: %v", opID, err)
		}
		return out

	case dispositionFailed:
		raw, err := json.Marshal(storedResult{Status: out.status, Body: out.body})
		if err != nil {
			d.logf("marshal failed assistant start receipt %s: %v", opID, err)
			_ = st.FinishAssistantStartOp(pctx, opID, db.AssistantStartOpUnknown, nil)
			return out
		}
		if err := st.FinishAssistantStartOp(pctx, opID, db.AssistantStartOpFailed, raw); err != nil {
			d.logf("finish failed assistant start receipt %s: %v", opID, err)
		}
		return out

	default: // dispositionUnknown
		var raw []byte
		if len(out.body) > 0 && out.status >= 200 && out.status <= 599 {
			raw, _ = json.Marshal(storedResult{Status: out.status, Body: out.body})
		}
		if err := st.FinishAssistantStartOp(pctx, opID, db.AssistantStartOpUnknown, raw); err != nil {
			d.logf("finish unknown assistant start receipt %s: %v", opID, err)
		}
		return out
	}
}

func (d *Deduper) resolveExisting(
	ctx context.Context,
	st Store,
	lang i18n.Lang,
	opID proto.StartOpID,
	caller string,
	digest string,
	op *db.AssistantStartOp,
	reconcile reconcileFunc,
) (Outcome, bool) {
	waitCtx, cancel := context.WithTimeout(ctx, d.waitTimeout())
	defer cancel()
	var ticker *time.Ticker
	defer func() {
		if ticker != nil {
			ticker.Stop()
		}
	}()

	for {
		if op.Caller != caller || op.Digest != digest {
			return conflictOutcome(lang), false
		}
		switch op.State {
		case db.AssistantStartOpDone:
			return decodeStoredOutcome(lang, op.Result, dispositionDone), false
		case db.AssistantStartOpFailed:
			return decodeStoredOutcome(lang, op.Result, dispositionFailed), false
		case db.AssistantStartOpUnknown:
			if !d.MayStillFinish(op, d.now()) {
				if reconcile != nil && op.TargetMachineID != "" {
					if rec, ok := reconcile(ctx, op.TargetMachineID); ok {
						if rec.disposition == dispositionDone {
							if raw, err := json.Marshal(storedResult{Status: rec.status, Body: rec.body}); err == nil {
								pctx, pcancel := context.WithTimeout(context.Background(), DefaultPersistTimeout)
								if err := st.ReconcileAssistantStartOp(pctx, opID, op.TargetMachineID, raw); err != nil {
									d.logf("reconcile assistant start receipt %s: %v", opID, err)
								}
								pcancel()
							}
							return rec, false
						}
						if rec.disposition == dispositionUnknown {
							return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt), false
						}
					}
				}
				if len(op.Result) > 0 {
					return decodeStoredOutcome(lang, op.Result, dispositionUnknown), false
				}
				return inDoubtOutcome(lang, codeSendInDoubt), false
			}
		case db.AssistantStartOpPending:
			// Wait for the owning slot to finish or forget the receipt.
		default:
			return inDoubtOutcome(lang, codeSendInDoubt), false
		}

		if ticker == nil {
			ticker = time.NewTicker(d.pollInterval())
		}
		select {
		case <-waitCtx.Done():
			// Still pending or within the post-restart grace window: return assistant_in_doubt so the hub lets a
			// subsequent retry reconcile once the owning slot writes the final receipt.
			return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt), false
		case <-ticker.C:
			fresh, err := st.AssistantStartOp(waitCtx, opID)
			if waitCtx.Err() != nil {
				return inDoubtOutcome(lang, assistantwire.CodeAssistantInDoubt), false
			}
			if err != nil {
				return receiptUnavailableOutcome(lang, err), false
			}
			if fresh == nil {
				// Released via ForgetAssistantStartOp after a retryable pre-start failure: re-claim cleanly.
				return Outcome{}, true
			}
			op = fresh
		}
	}
}

func decodeStoredOutcome(lang i18n.Lang, raw []byte, disp outcomeDisposition) Outcome {
	var res storedResult
	if len(raw) == 0 || json.Unmarshal(raw, &res) != nil || res.Status < 200 || res.Status > 599 {
		return inDoubtOutcome(lang, codeSendInDoubt)
	}
	return Outcome{status: res.Status, body: res.Body, disposition: disp}
}

func conflictOutcome(lang i18n.Lang) Outcome {
	status, body := CaptureResponse(lang, func(w http.ResponseWriter) {
		apierr.WriteCode(w, http.StatusConflict, codeOpIDReused, i18n.Err("http-status.conflict"))
	})
	return Failed(status, body)
}

func inDoubtOutcome(lang i18n.Lang, code string) Outcome {
	status, body := CaptureResponse(lang, func(w http.ResponseWriter) {
		b := apierr.CodeBody(w, http.StatusBadGateway, code, i18n.Err("hub-bus_forward.send_in_doubt"))
		b["delivered"] = "unknown"
		b["retryable"] = false
		apierr.WriteBody(w, http.StatusBadGateway, b)
	})
	return Unknown(status, body)
}

func receiptUnavailableOutcome(lang i18n.Lang, err error) Outcome {
	status, body := CaptureResponse(lang, func(w http.ResponseWriter) {
		b := apierr.CodeBody(w, http.StatusServiceUnavailable, codeReceiptTempFail, err)
		b["delivered"] = "none"
		b["retryable"] = true
		apierr.WriteBody(w, http.StatusServiceUnavailable, b)
	})
	return Retryable(status, body)
}

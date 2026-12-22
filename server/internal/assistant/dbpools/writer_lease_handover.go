package dbpools

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/writerlease"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	// DefaultHandoverD3PollInterval is the cadence for re-checking live audio streams during D3 deferral.
	DefaultHandoverD3PollInterval = 10 * time.Second
	// DefaultHandoverD3MaxDefer bounds D3 active-audio-stream deferral before aborting preflight.
	DefaultHandoverD3MaxDefer = 2 * time.Hour
	// DefaultHandoverDrainTimeout is the Phase-2 drain ceiling for in-flight RPCs, SideEffectGate, and queues.
	DefaultHandoverDrainTimeout = 5 * time.Second
	// DefaultHandoverHoldDuration is the Hub/Node hold budget advertised in manager.handover begin.
	DefaultHandoverHoldDuration = 15 * time.Second
	// DefaultHandoverLeaseWindow is the Postgres handover_until window set by HandoverManagerWriterLease.
	DefaultHandoverLeaseWindow = 30 * time.Second
	// DefaultHandoverChildConfirmTimeout is the child Stage-A confirm budget (15s hold < 20s confirm < 2m update).
	DefaultHandoverChildConfirmTimeout = 20 * time.Second
	// DefaultHandoverProbationTTL bounds the initial probation lease TTL above DefaultHandoverChildConfirmTimeout
	// so a prematurely exited probation child's lease never expires and loses its takeback_token before childDeadline.
	DefaultHandoverProbationTTL = DefaultHandoverChildConfirmTimeout + 5*time.Second
	// DefaultHandoverTakeBackTimeout bounds automatic TakeBack DB/control operations.
	DefaultHandoverTakeBackTimeout = 5 * time.Second
)

var (
	// ErrHotHandoverDisabled reports that PERSONA_MANAGER_HOT_HANDOVER is not enabled.
	ErrHotHandoverDisabled = errors.New("manager hot handover is disabled (PERSONA_MANAGER_HOT_HANDOVER=off)")
	// ErrHandoverNoActiveLease reports that preflight found no active non-probation writer lease.
	ErrHandoverNoActiveLease = errors.New("manager hot handover preflight: no active non-probation writer lease")
	// ErrHandoverD3DeferredTimeout reports that live audio streams did not finish before the 2h D3 ceiling.
	ErrHandoverD3DeferredTimeout = errors.New("manager hot handover preflight: active audio stream deferral timed out")
	// ErrHandoverDrainTimeout reports that in-flight RPCs or async queues did not drain within the 5s budget.
	ErrHandoverDrainTimeout = errors.New("manager hot handover: 5s drain timed out")
	// ErrHandoverStageAVerifyFailed reports that child Stage-A self-checks failed before Confirm.
	ErrHandoverStageAVerifyFailed = errors.New("manager hot handover: Stage-A probation verification failed")
	// ErrHandoverTokensMissing reports that assistant.handover did not contain valid tokens for the requested generation.
	ErrHandoverTokensMissing = errors.New("manager hot handover: missing or invalid handover tokens")
	// ErrHandoverTakeBackFailed reports that automatic TakeBack could not reclaim the writer lease after handover failure.
	ErrHandoverTakeBackFailed = errors.New("manager hot handover takeback lease")
)

// HandoverLeaseStore is the Postgres lease + probation overlay surface required for zero-503 hot handover.
type HandoverLeaseStore interface {
	WriterLeaseStore
	HandoverManagerWriterLease(ctx context.Context, l *db.ManagerWriterLease, handoverTo, takebackToken string, ttl time.Duration) error
	AdoptManagerWriterLease(ctx context.Context, holder, handoverToken string, ttl time.Duration) (*db.ManagerWriterLease, error)
	ConfirmManagerWriterLease(ctx context.Context, l *db.ManagerWriterLease, overlay []db.SettingOverlayOp) error
	TakeBackManagerWriterLease(ctx context.Context, holder, takebackToken string, ttl time.Duration) (*db.ManagerWriterLease, error)
	EnableProbationOverlay(allowedKeys ...string)
	DisableProbationOverlay()
	ProbationOverlayEnabled() bool
}

// DefaultProbationOverlayKeys returns the audited Stage-A startup-safe settings keys whitelisted for
// buffered in-memory writes during probation. Never includes assistant.writer_lease, assistant.handover,
// or irreversible policy keys like assistant.modules (which must fail closed with ErrWriterLeaseProbation).
func DefaultProbationOverlayKeys(extra ...string) []string {
	keys := []string{
		"hub.warm_machines",
		"devices.replay_points",
		"assistant.node_recovery",
	}
	for _, k := range extra {
		k = strings.TrimSpace(k)
		if k != "" && k != db.ManagerWriterLeaseKey && k != writerlease.HandoverSettingKey && !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	return keys
}

func markHandoverRolledBack(fn func(context.Context, int64) error, gen int64, logf func(string, ...any)) {
	if fn == nil || gen <= 0 {
		return
	}
	const attempts = 2
	var lastErr error
	for range attempts {
		rbCtx, cancel := context.WithTimeout(db.Control(context.Background()), 3*time.Second)
		lastErr = fn(rbCtx, gen)
		cancel()
		if lastErr == nil {
			return
		}
	}
	if logf != nil {
		logf("handover mark rolled back (generation %d) failed after %d attempts: %v", gen, attempts, lastErr)
	}
}

func randomHandoverSecret() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// PreparedHandover holds the immutable state of a frozen parent awaiting child Stage-A adoption and confirm.
type PreparedHandover struct {
	generation        int64
	fromEpoch         int64
	expectedNextEpoch int64
	successorToken    string
	takebackToken     string
}

func (p *PreparedHandover) Generation() int64        { return p.generation }
func (p *PreparedHandover) FromEpoch() int64         { return p.fromEpoch }
func (p *PreparedHandover) ExpectedNextEpoch() int64 { return p.expectedNextEpoch }
func (p *PreparedHandover) SuccessorToken() string   { return p.successorToken }
func (p *PreparedHandover) TakeBackToken() string    { return p.takebackToken }
func (p *PreparedHandover) EnvSpec() string {
	return assistantwire.FormatHandoverSpec(p.generation, false)
}
func (p *PreparedHandover) TakeBackEnvSpec() string {
	return assistantwire.FormatHandoverSpec(p.generation, true)
}

// HandoverOutcome summarizes the final outcome of a parent-driven hot handover attempt.
type HandoverOutcome struct {
	confirmed  bool
	rolledBack bool
	generation int64
	epoch      int64
}

func (o HandoverOutcome) Confirmed() bool   { return o.confirmed }
func (o HandoverOutcome) RolledBack() bool  { return o.rolledBack }
func (o HandoverOutcome) Generation() int64 { return o.generation }
func (o HandoverOutcome) Epoch() int64      { return o.epoch }

// HandoverCoordinator executes the phased zero-503 Manager Hot Handover state machine:
// Preflight (lease + pool health + D3 audio deferral) -> Freeze -> 5s Drain + Class-C Snapshot ->
// HandoverManagerWriterLease -> Child Stage-A Confirm OR automatic TakeBack rollback.
type HandoverCoordinator struct {
	store               HandoverLeaseStore
	session             *WriterLeaseSession
	watch               *writerlease.Watch
	holder              string
	leaseTTL            time.Duration
	d3PollInterval      time.Duration
	d3MaxDefer          time.Duration
	drainTimeout        time.Duration
	holdDuration        time.Duration
	leaseWindow         time.Duration
	childConfirmTimeout time.Duration
	forceEnabled        bool
	logf                func(string, ...any)

	poolProbe          func(context.Context) error
	activeAudioStreams func() int
	notifyHub          func(context.Context, assistantwire.ManagerHandover) error
	notifyNodes        func(context.Context, assistantwire.ManagerHandover) int
	waitRPCs           func(context.Context) bool
	drainBusEvents     func(context.Context) bool
	drainDeviceQueues  func(context.Context) bool
	drainService       func(time.Duration) bool
	captureSnapshot    func(ctx context.Context, successorToken, takebackToken string) (int64, error)
	markRolledBack     func(ctx context.Context, gen int64) error
	resumeAfterAbort   func(context.Context)
}

// NewHandoverCoordinator constructs a coordinator with safe production defaults.
func NewHandoverCoordinator(store HandoverLeaseStore, session *WriterLeaseSession, watch *writerlease.Watch, holder string, leaseTTL time.Duration) *HandoverCoordinator {
	if leaseTTL <= 0 {
		leaseTTL = 15 * time.Second
	}
	return &HandoverCoordinator{
		store:               store,
		session:             session,
		watch:               watch,
		holder:              holder,
		leaseTTL:            leaseTTL,
		d3PollInterval:      DefaultHandoverD3PollInterval,
		d3MaxDefer:          DefaultHandoverD3MaxDefer,
		drainTimeout:        DefaultHandoverDrainTimeout,
		holdDuration:        DefaultHandoverHoldDuration,
		leaseWindow:         DefaultHandoverLeaseWindow,
		childConfirmTimeout: DefaultHandoverChildConfirmTimeout,
		logf:                func(string, ...any) {},
	}
}

func (c *HandoverCoordinator) WithForceEnabled(on bool) *HandoverCoordinator {
	c.forceEnabled = on
	return c
}
func (c *HandoverCoordinator) WithLogf(fn func(string, ...any)) *HandoverCoordinator {
	if fn != nil {
		c.logf = fn
	}
	return c
}
func (c *HandoverCoordinator) WithTimings(d3Poll, d3MaxDefer, drain, hold, leaseWindow, childConfirm time.Duration) *HandoverCoordinator {
	if d3Poll > 0 {
		c.d3PollInterval = d3Poll
	}
	if d3MaxDefer > 0 {
		c.d3MaxDefer = d3MaxDefer
	}
	if drain > 0 {
		c.drainTimeout = drain
	}
	if hold > 0 {
		c.holdDuration = hold
	}
	if leaseWindow > 0 {
		c.leaseWindow = leaseWindow
	}
	if childConfirm > 0 {
		c.childConfirmTimeout = childConfirm
	}
	return c
}
func (c *HandoverCoordinator) WithPoolProbe(fn func(context.Context) error) *HandoverCoordinator {
	c.poolProbe = fn
	return c
}
func (c *HandoverCoordinator) WithActiveAudioStreams(fn func() int) *HandoverCoordinator {
	c.activeAudioStreams = fn
	return c
}
func (c *HandoverCoordinator) WithHubNotifier(fn func(context.Context, assistantwire.ManagerHandover) error) *HandoverCoordinator {
	c.notifyHub = fn
	return c
}
func (c *HandoverCoordinator) WithNodesNotifier(fn func(context.Context, assistantwire.ManagerHandover) int) *HandoverCoordinator {
	c.notifyNodes = fn
	return c
}
func (c *HandoverCoordinator) WithDrainers(
	waitRPCs func(context.Context) bool,
	drainBusEvents func(context.Context) bool,
	drainDeviceQueues func(context.Context) bool,
	drainService func(time.Duration) bool,
) *HandoverCoordinator {
	c.waitRPCs = waitRPCs
	c.drainBusEvents = drainBusEvents
	c.drainDeviceQueues = drainDeviceQueues
	c.drainService = drainService
	return c
}
func (c *HandoverCoordinator) WithSnapshotHooks(
	capture func(ctx context.Context, successorToken, takebackToken string) (int64, error),
	markRolledBack func(ctx context.Context, gen int64) error,
) *HandoverCoordinator {
	c.captureSnapshot = capture
	c.markRolledBack = markRolledBack
	return c
}
func (c *HandoverCoordinator) WithResumeAfterAbort(fn func(context.Context)) *HandoverCoordinator {
	c.resumeAfterAbort = fn
	return c
}

func (c *HandoverCoordinator) enabled() bool {
	return c != nil && (c.forceEnabled || assistantwire.HotHandoverEnabled())
}

func (c *HandoverCoordinator) liveAudioCount() int {
	total := 0
	if c.watch != nil {
		total += c.watch.ActiveAudioStreams()
	}
	if c.activeAudioStreams != nil {
		total += c.activeAudioStreams()
	}
	return total
}

func (c *HandoverCoordinator) broadcastControl(ctx context.Context, msg assistantwire.ManagerHandover) {
	if c.notifyHub != nil {
		if err := c.notifyHub(ctx, msg); err != nil {
			c.logf("handover control to hub (phase=%s epoch=%d): %v", msg.Phase.String(), msg.Epoch, err)
		}
	}
	if c.notifyNodes != nil {
		c.notifyNodes(ctx, msg)
	}
}

// Preflight verifies hot-handover eligibility: feature flag enabled, active non-probation writer lease,
// healthy database PoolLease, and zero live D3 real-time audio streams (deferring up to 2h ceiling).
func (c *HandoverCoordinator) Preflight(ctx context.Context) error {
	return c.preflightUntil(ctx, time.Now().Add(c.d3MaxDefer))
}

func (c *HandoverCoordinator) preflightUntil(ctx context.Context, d3Deadline time.Time) error {
	if !c.enabled() {
		return ErrHotHandoverDisabled
	}
	if c.store == nil || c.session == nil {
		return ErrHandoverNoActiveLease
	}
	lease := c.session.Handle().Current()
	if lease == nil || lease.Probation || lease.Epoch <= 0 {
		return ErrHandoverNoActiveLease
	}
	if c.poolProbe != nil {
		if err := c.poolProbe(db.Control(ctx)); err != nil {
			return fmt.Errorf("manager hot handover preflight pool probe: %w", err)
		}
	}
	if c.liveAudioCount() == 0 {
		return nil
	}
	deferCtx, cancel := context.WithDeadline(ctx, d3Deadline)
	defer cancel()
	tick := time.NewTicker(c.d3PollInterval)
	defer tick.Stop()
	for {
		if c.liveAudioCount() == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deferCtx.Done():
			return ErrHandoverD3DeferredTimeout
		case <-tick.C:
		}
	}
}

// FreezeAndPrepare runs Preflight -> Freeze -> Begin broadcast -> 5s Drain -> Class-C Snapshot ->
// HandoverManagerWriterLease (30s handover_until). On any pre-lease failure it cleanly thaws the parent.
func (c *HandoverCoordinator) FreezeAndPrepare(ctx context.Context) (*PreparedHandover, error) {
	d3Deadline := time.Now().Add(c.d3MaxDefer)
	var curLease *db.ManagerWriterLease
	var gate interface {
		FreezeEnforced(string)
		Drain(context.Context) error
		Open()
	}
	for {
		if err := c.preflightUntil(ctx, d3Deadline); err != nil {
			return nil, err
		}
		curLease = c.session.Handle().Current()
		if curLease == nil || curLease.Probation || curLease.Epoch <= 0 {
			return nil, ErrHandoverNoActiveLease
		}
		if g := c.session.Gate(); g != nil {
			gate = g
		}
		if c.watch != nil {
			c.watch.SetPlannedHandover(true)
			c.watch.CloseD3Admission()
		}
		if gate != nil {
			gate.FreezeEnforced("handover")
		}
		// Close the TOCTOU window: if a D3 audio stream entered right before CloseD3Admission, thaw
		// and re-loop back to preflight polling within the remaining d3MaxDefer (2h) budget.
		if c.liveAudioCount() == 0 {
			break
		}
		if c.watch != nil {
			c.watch.ReopenD3Admission()
			c.watch.SetPlannedHandover(false)
		}
		if gate != nil {
			gate.Open()
		}
		rem := time.Until(d3Deadline)
		if rem <= 0 {
			return nil, ErrHandoverD3DeferredTimeout
		}
		wait := min(c.d3PollInterval, rem)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	thawPreLease := func(reason string, notify bool) {
		if notify {
			abortCtx, cancel := context.WithTimeout(context.Background(), DefaultHandoverTakeBackTimeout)
			c.broadcastControl(abortCtx, assistantwire.ManagerHandover{
				Phase:  assistantwire.HandoverPhaseAborted,
				Epoch:  curLease.Epoch,
				Reason: reason,
			})
			cancel()
		}
		if c.resumeAfterAbort != nil {
			c.resumeAfterAbort(context.Background())
		}
		if c.watch != nil {
			c.watch.ReopenD3Admission()
			c.watch.SetPlannedHandover(false)
		}
		if gate != nil {
			gate.Open()
		}
	}

	succTok, err := randomHandoverSecret()
	if err != nil {
		thawPreLease("token_gen_failed", false)
		return nil, err
	}
	tbTok, err := randomHandoverSecret()
	if err != nil {
		thawPreLease("token_gen_failed", false)
		return nil, err
	}

	beginMsg := assistantwire.ManagerHandover{
		Phase:             assistantwire.HandoverPhaseBegin,
		Epoch:             curLease.Epoch,
		ExpectedNextEpoch: curLease.Epoch + 1,
		HoldMS:            c.holdDuration.Milliseconds(),
	}
	if c.notifyHub != nil {
		if err := c.notifyHub(ctx, beginMsg); err != nil {
			thawPreLease("hub_begin_failed", false)
			return nil, fmt.Errorf("manager hot handover hub begin: %w", err)
		}
	}
	if c.notifyNodes != nil {
		c.notifyNodes(ctx, beginMsg)
	}

	// Phase 2: bounded 5s drain of in-flight RPCs, SideEffectGate, BusHub.events, device queues, and service timers.
	drainDeadline := time.Now().Add(c.drainTimeout)
	drainCtx, drainCancel := context.WithDeadline(ctx, drainDeadline)
	drained := true
	if c.waitRPCs != nil && !c.waitRPCs(drainCtx) {
		drained = false
	}
	if drained && gate != nil {
		if err := gate.Drain(drainCtx); err != nil {
			drained = false
		}
	}
	if drained && c.drainBusEvents != nil && !c.drainBusEvents(drainCtx) {
		drained = false
	}
	if drained && c.drainDeviceQueues != nil && !c.drainDeviceQueues(drainCtx) {
		drained = false
	}
	if drained && c.drainService != nil {
		rem := time.Until(drainDeadline)
		if rem <= 0 || !c.drainService(rem) {
			drained = false
		}
	}
	drainCancel()
	if !drained {
		thawPreLease("drain_timeout", true)
		return nil, ErrHandoverDrainTimeout
	}

	// Capture Class-C snapshots with one-time handover/takeback tokens while parent still holds the active DB lease.
	var gen int64
	if c.captureSnapshot != nil {
		snapCtx, snapCancel := context.WithTimeout(db.Control(ctx), DefaultHandoverTakeBackTimeout)
		var serr error
		gen, serr = c.captureSnapshot(snapCtx, succTok, tbTok)
		snapCancel()
		if serr != nil {
			thawPreLease("snapshot_failed", true)
			return nil, fmt.Errorf("manager hot handover capture snapshot: %w", serr)
		}
	}

	// Pause background lease renewal before fencing the old token in Postgres so Renew/Reclaim cannot fire onLost/Fence.
	c.session.PauseRenewal()
	if err := c.store.HandoverManagerWriterLease(db.Control(ctx), curLease, succTok, tbTok, c.leaseWindow); err != nil {
		if !errors.Is(err, db.ErrWriterLeaseLost) && !errors.Is(err, db.ErrWriterLeaseProbation) {
			// Ambiguous transport failure: Postgres may have committed handover_to/takeback_token.
			// Probe TakeBack before resuming renewal so the parent recovers cleanly instead of self-fencing.
			tbStarted := time.Now()
			tbCtx, tbCancel := context.WithTimeout(db.Control(context.Background()), DefaultHandoverTakeBackTimeout)
			tbLease, tbErr := c.store.TakeBackManagerWriterLease(tbCtx, c.holder, tbTok, c.leaseTTL)
			tbCancel()
			if tbErr == nil && tbLease != nil {
				c.session.SwapLeaseAndRefreshAt(tbLease, tbStarted, true)
				curLease = tbLease
			} else {
				c.session.ResumeRenewal()
			}
		} else {
			c.session.ResumeRenewal()
		}
		if gen > 0 {
			markHandoverRolledBack(c.markRolledBack, gen, c.logf)
		}
		thawPreLease("handover_lease_failed", true)
		return nil, fmt.Errorf("manager hot handover lease transition: %w", err)
	}

	return &PreparedHandover{
		generation:        gen,
		fromEpoch:         curLease.Epoch,
		expectedNextEpoch: curLease.Epoch + 1,
		successorToken:    succTok,
		takebackToken:     tbTok,
	}, nil
}

// TakeBack automatically reclaims the writer lease (whether pre-adopt or post-adopt probation),
// updates LeaseHandle/WriterLeaseFence/WakeGuard, discards any probation overlay, broadcasts
// manager.handover {phase: "aborted", epoch: newEpoch} to Hub & Nodes (0 503s), and reopens the parent.
func (c *HandoverCoordinator) TakeBack(ctx context.Context, prep *PreparedHandover, reason string) (*db.ManagerWriterLease, error) {
	if prep == nil {
		return nil, errors.New("manager hot handover takeback: nil prepared handover")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tbStarted := time.Now()
	tbCtx, cancel := context.WithTimeout(db.Control(ctx), DefaultHandoverTakeBackTimeout)
	defer cancel()
	newLease, err := c.store.TakeBackManagerWriterLease(tbCtx, c.holder, prep.takebackToken, c.leaseTTL)
	if err != nil {
		if errors.Is(err, db.ErrWriterLeaseLost) && c.session != nil {
			c.session.TriggerLost()
		}
		return nil, fmt.Errorf("%w: %w", ErrHandoverTakeBackFailed, err)
	}
	c.store.DisableProbationOverlay()
	c.session.SwapLeaseAndRefreshAt(newLease, tbStarted, true)
	if prep.generation > 0 {
		markHandoverRolledBack(c.markRolledBack, prep.generation, c.logf)
	}
	if c.resumeAfterAbort != nil {
		c.resumeAfterAbort(tbCtx)
	}
	if c.watch != nil {
		c.watch.ReopenD3Admission()
		c.watch.SetPlannedHandover(false)
	}
	if gate := c.session.Gate(); gate != nil {
		gate.Open()
	}
	c.broadcastControl(tbCtx, assistantwire.ManagerHandover{
		Phase:      assistantwire.HandoverPhaseAborted,
		Epoch:      newLease.Epoch,
		Generation: prep.generation,
		Reason:     reason,
	})
	return newLease, nil
}

// RunParentHandover executes the full parent-side zero-503 handover: FreezeAndPrepare ->
// launchChild (bounded by childConfirmTimeout, default 20s) -> automatic TakeBack on ANY failure/timeout.
func (c *HandoverCoordinator) RunParentHandover(
	ctx context.Context,
	launchChild func(ctx context.Context, prep *PreparedHandover) error,
) (HandoverOutcome, error) {
	prep, err := c.FreezeAndPrepare(ctx)
	if err != nil {
		return HandoverOutcome{}, err
	}
	if launchChild == nil {
		tbLease, tbErr := c.TakeBack(context.Background(), prep, "missing_child_launcher")
		if tbErr != nil {
			return HandoverOutcome{}, errors.Join(errors.New("missing child launcher"), tbErr)
		}
		return HandoverOutcome{rolledBack: true, generation: prep.generation, epoch: tbLease.Epoch}, errors.New("missing child launcher")
	}
	childCtx, childCancel := context.WithTimeout(ctx, c.childConfirmTimeout)
	childErr := launchChild(childCtx, prep)
	childCancel()
	if childErr == nil {
		// Success: successor confirmed. Parent stays frozen and skips lease release on exit.
		c.session.SetSkipRelease(true)
		return HandoverOutcome{
			confirmed:  true,
			generation: prep.generation,
			epoch:      prep.expectedNextEpoch,
		}, nil
	}
	// Pre-adopt failure, post-adopt Stage-A failure, or 20s confirm timeout: automatically TakeBack.
	tbLease, tbErr := c.TakeBack(context.Background(), prep, childErr.Error())
	if tbErr != nil {
		return HandoverOutcome{}, errors.Join(childErr, tbErr)
	}
	return HandoverOutcome{
		rolledBack: true,
		generation: prep.generation,
		epoch:      tbLease.Epoch,
	}, childErr
}

// ChildStageAConfig carries the hooks needed by a successor manager starting under PERSONA_MANAGER_HANDOVER.
type ChildStageAConfig struct {
	store               HandoverLeaseStore
	holder              string
	leaseTTL            time.Duration
	releaseTimeout      time.Duration
	confirmTimeout      time.Duration
	overlayKeys         []string
	forceEnabled        bool
	onLost              func()
	logf                func(string, ...any)
	readTokens          func(ctx context.Context, gen int64) (successorToken, takebackToken string, ok bool, err error)
	restoreSnapshot     func(ctx context.Context) (int64, error)
	confirmSnapshot     func(ctx context.Context, gen int64) error
	markRolledBack      func(ctx context.Context, gen int64) error
	connectProbationHub func(ctx context.Context, sess *WriterLeaseSession) error
	hubProbationReady   func() bool
	probationEscapes    func() int64
	verifyStageA        func(ctx context.Context, sess *WriterLeaseSession) error
	armStageB           func()
	notifyHub           func(ctx context.Context, msg assistantwire.ManagerHandover) error
	closeProbationConn  func()
	notifyNodes         func(ctx context.Context, msg assistantwire.ManagerHandover) int
}

// NewChildStageAConfig creates a ChildStageAConfig with safe defaults.
func NewChildStageAConfig(store HandoverLeaseStore, holder string, leaseTTL, releaseTimeout time.Duration) *ChildStageAConfig {
	if leaseTTL <= 0 {
		leaseTTL = 15 * time.Second
	}
	if releaseTimeout <= 0 {
		releaseTimeout = 3 * time.Second
	}
	return &ChildStageAConfig{
		store:          store,
		holder:         holder,
		leaseTTL:       leaseTTL,
		releaseTimeout: releaseTimeout,
		confirmTimeout: DefaultHandoverChildConfirmTimeout,
		overlayKeys:    DefaultProbationOverlayKeys(),
		logf:           func(string, ...any) {},
	}
}

func (cfg *ChildStageAConfig) WithForceEnabled(on bool) *ChildStageAConfig {
	cfg.forceEnabled = on
	return cfg
}
func (cfg *ChildStageAConfig) WithConfirmTimeout(d time.Duration) *ChildStageAConfig {
	if d > 0 {
		cfg.confirmTimeout = d
	}
	return cfg
}
func (cfg *ChildStageAConfig) WithOverlayKeys(keys ...string) *ChildStageAConfig {
	cfg.overlayKeys = DefaultProbationOverlayKeys(keys...)
	return cfg
}
func (cfg *ChildStageAConfig) WithOnLost(fn func()) *ChildStageAConfig {
	cfg.onLost = fn
	return cfg
}
func (cfg *ChildStageAConfig) WithLogf(fn func(string, ...any)) *ChildStageAConfig {
	if fn != nil {
		cfg.logf = fn
	}
	return cfg
}
func (cfg *ChildStageAConfig) WithSnapshotHooks(
	readTokens func(ctx context.Context, gen int64) (successorToken, takebackToken string, ok bool, err error),
	restore func(ctx context.Context) (int64, error),
	confirm func(ctx context.Context, gen int64) error,
	markRolledBack func(ctx context.Context, gen int64) error,
) *ChildStageAConfig {
	cfg.readTokens = readTokens
	cfg.restoreSnapshot = restore
	cfg.confirmSnapshot = confirm
	cfg.markRolledBack = markRolledBack
	return cfg
}
func (cfg *ChildStageAConfig) WithProbationHooks(
	connectHub func(ctx context.Context, sess *WriterLeaseSession) error,
	hubReady func() bool,
	escapes func() int64,
	verify func(ctx context.Context, sess *WriterLeaseSession) error,
	armStageB func(),
) *ChildStageAConfig {
	cfg.connectProbationHub = connectHub
	cfg.hubProbationReady = hubReady
	cfg.probationEscapes = escapes
	cfg.verifyStageA = verify
	cfg.armStageB = armStageB
	return cfg
}
func (cfg *ChildStageAConfig) WithNotifiers(
	hubFn func(ctx context.Context, msg assistantwire.ManagerHandover) error,
	nodesFn func(ctx context.Context, msg assistantwire.ManagerHandover) int,
) *ChildStageAConfig {
	cfg.notifyHub = hubFn
	cfg.notifyNodes = nodesFn
	return cfg
}
func (cfg *ChildStageAConfig) WithCloseProbationConn(fn func()) *ChildStageAConfig {
	cfg.closeProbationConn = fn
	return cfg
}

// ChildStageAResult is returned by RunChildStageA on successful Confirm or TakeBack.
type ChildStageAResult struct {
	session    *WriterLeaseSession
	generation int64
	epoch      int64
	confirmed  bool
	tookBack   bool
}

func (r *ChildStageAResult) Session() *WriterLeaseSession { return r.session }
func (r *ChildStageAResult) Generation() int64            { return r.generation }
func (r *ChildStageAResult) Epoch() int64                 { return r.epoch }
func (r *ChildStageAResult) Confirmed() bool              { return r.confirmed }
func (r *ChildStageAResult) TookBack() bool               { return r.tookBack }

// RunChildStageA executes the successor (or child-mode rollback <G+1>:takeback) startup state machine:
//   - Normal (<G+1>): AdoptManagerWriterLease (probation=true) -> EnterProbationEnforced + EnableProbationOverlay ->
//     restore Class-C snapshot (without confirming/arming Stage-B) -> connect Hub probation slot ->
//     Stage-A Verify (0 probation escapes, 0 gate bypasses, probation slot attached) ->
//     ConfirmManagerWriterLease (single-tx overlay flush + probation=false) -> ConfirmHandoverSnapshot ->
//     SideEffectGate.Open() -> arm Stage-B timers -> send manager.handover {phase: "confirmed"}.
//   - Rollback (<G+1>:takeback): TakeBackManagerWriterLease -> restore + confirm -> arm Stage-B ->
//     send manager.handover {phase: "aborted"}.
func RunChildStageA(ctx context.Context, generation int64, takeBack bool, cfg *ChildStageAConfig) (*ChildStageAResult, error) {
	if cfg == nil || cfg.store == nil {
		return nil, ErrHandoverNoActiveLease
	}
	if !cfg.forceEnabled && !assistantwire.HotHandoverEnabled() {
		return nil, ErrHotHandoverDisabled
	}
	if cfg.readTokens == nil {
		return nil, ErrHandoverTokensMissing
	}
	succTok, tbTok, ok, err := cfg.readTokens(db.Control(ctx), generation)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrHandoverTokensMissing
	}

	if takeBack {
		if strings.TrimSpace(tbTok) == "" {
			return nil, ErrHandoverTokensMissing
		}
		tbLease, err := cfg.store.TakeBackManagerWriterLease(db.Control(ctx), cfg.holder, tbTok, cfg.leaseTTL)
		if err != nil {
			return nil, fmt.Errorf("child takeback writer lease: %w", err)
		}
		sess := StartAdoptedWriterLeaseSession(ctx, cfg.store, tbLease, false, cfg.leaseTTL, cfg.releaseTimeout, cfg.onLost, cfg.logf)
		var restoredGen int64
		if cfg.restoreSnapshot != nil {
			g, rerr := cfg.restoreSnapshot(ctx)
			if rerr != nil {
				cfg.logf("handover takeback snapshot restore failed (generation %d): %v; preserving snapshot for recovery", generation, rerr)
				sess.StopAndRelease()
				return nil, fmt.Errorf("child takeback restore snapshot (generation %d): %w", generation, rerr)
			}
			if generation > 0 && g != generation {
				cfg.logf("handover takeback snapshot generation mismatch (got %d, want %d); preserving snapshot for recovery", g, generation)
				sess.StopAndRelease()
				return nil, fmt.Errorf("child takeback restore snapshot generation mismatch: got %d, want %d", g, generation)
			}
			restoredGen = g
		}
		if cfg.markRolledBack != nil && generation > 0 {
			markHandoverRolledBack(cfg.markRolledBack, generation, cfg.logf)
		} else if cfg.confirmSnapshot != nil && restoredGen > 0 {
			_ = cfg.confirmSnapshot(db.Control(ctx), restoredGen)
		}
		if cfg.armStageB != nil {
			cfg.armStageB()
		}
		abortMsg := assistantwire.ManagerHandover{
			Phase:      assistantwire.HandoverPhaseAborted,
			Epoch:      tbLease.Epoch,
			Generation: generation,
			Reason:     "child_takeback",
		}
		if cfg.notifyHub != nil {
			_ = cfg.notifyHub(ctx, abortMsg)
		}
		if cfg.notifyNodes != nil {
			cfg.notifyNodes(ctx, abortMsg)
		}
		return &ChildStageAResult{
			session:    sess,
			generation: generation,
			epoch:      tbLease.Epoch,
			tookBack:   true,
		}, nil
	}

	if strings.TrimSpace(succTok) == "" {
		return nil, ErrHandoverTokensMissing
	}
	verifyCtx, verifyCancel := context.WithTimeout(ctx, cfg.confirmTimeout)
	defer verifyCancel()

	probLease, err := cfg.store.AdoptManagerWriterLease(db.Control(verifyCtx), cfg.holder, succTok, cfg.leaseTTL)
	if err != nil {
		return nil, fmt.Errorf("child adopt writer lease: %w", err)
	}
	cfg.store.EnableProbationOverlay(cfg.overlayKeys...)
	sess := StartAdoptedWriterLeaseSession(ctx, cfg.store, probLease, true, cfg.leaseTTL, cfg.releaseTimeout, cfg.onLost, cfg.logf)
	var probationEscapes atomic.Int64
	abortProbation := func(cause error) (*ChildStageAResult, error) {
		cfg.store.DisableProbationOverlay()
		if gate := sess.Gate(); gate != nil {
			gate.Fence("probation_aborted")
		}
		// Leave lease row unreleased (probation=true, holder=handover_to) so parent TakeBack succeeds cleanly.
		sess.StopWithoutRelease()
		return nil, cause
	}

	// Restore Class-C snapshots in Stage A WITHOUT confirming generation and WITHOUT arming Stage-B timers.
	var restoredGen int64
	if cfg.restoreSnapshot != nil {
		var rerr error
		restoredGen, rerr = cfg.restoreSnapshot(verifyCtx)
		if rerr != nil {
			if errors.Is(rerr, db.ErrWriterLeaseProbation) {
				probationEscapes.Add(1)
			}
			return abortProbation(fmt.Errorf("%w: restore snapshot: %w", ErrHandoverStageAVerifyFailed, rerr))
		}
		if generation > 0 && restoredGen != generation {
			return abortProbation(fmt.Errorf("%w: restore snapshot generation mismatch: got %d, want %d", ErrHandoverStageAVerifyFailed, restoredGen, generation))
		}
	}

	// Connect Hub probation slot (probation: true, writer_epoch: e+1; never overwrites current or triggers 4001).
	if cfg.connectProbationHub != nil {
		if cerr := cfg.connectProbationHub(verifyCtx, sess); cerr != nil {
			return abortProbation(fmt.Errorf("%w: connect hub probation slot: %v", ErrHandoverStageAVerifyFailed, cerr))
		}
	}

	// Run custom Stage-A self-checks.
	if cfg.verifyStageA != nil {
		if verr := cfg.verifyStageA(verifyCtx, sess); verr != nil {
			if errors.Is(verr, db.ErrWriterLeaseProbation) {
				probationEscapes.Add(1)
			}
			return abortProbation(fmt.Errorf("%w: %v", ErrHandoverStageAVerifyFailed, verr))
		}
	}

	// Stage-A invariants: zero ErrWriterLeaseProbation escapes, zero SideEffectGate bypasses, probation slot ready.
	totalEscapes := probationEscapes.Load()
	if cfg.probationEscapes != nil {
		totalEscapes += cfg.probationEscapes()
	}
	if totalEscapes > 0 {
		return abortProbation(fmt.Errorf("%w: observed %d ErrWriterLeaseProbation escape(s)", ErrHandoverStageAVerifyFailed, totalEscapes))
	}
	if gate := sess.Gate(); gate != nil && gate.BypassCount() > 0 {
		return abortProbation(fmt.Errorf("%w: observed %d SideEffectGate bypass(es)", ErrHandoverStageAVerifyFailed, gate.BypassCount()))
	}
	if cfg.hubProbationReady != nil && !cfg.hubProbationReady() {
		return abortProbation(fmt.Errorf("%w: hub probation slot not attached", ErrHandoverStageAVerifyFailed))
	}
	if verifyCtx.Err() != nil {
		return abortProbation(fmt.Errorf("%w: %v", ErrHandoverStageAVerifyFailed, verifyCtx.Err()))
	}

	// Atomic Confirm (Stage A -> Stage B): flush overlay + clear probation in one Postgres tx.
	if err := cfg.store.ConfirmManagerWriterLease(db.Control(verifyCtx), probLease, nil); err != nil {
		return abortProbation(fmt.Errorf("confirm manager writer lease: %w", err))
	}
	confirmedLease := *probLease
	confirmedLease.Probation = false
	sess.SwapLeaseAndRefreshAt(&confirmedLease, time.Time{}, false)

	confirmGen := restoredGen
	if confirmGen <= 0 {
		confirmGen = generation
	}
	if cfg.confirmSnapshot != nil && confirmGen > 0 {
		if cerr := cfg.confirmSnapshot(db.Control(ctx), confirmGen); cerr != nil {
			cfg.logf("handover snapshot confirm (generation %d): %v", confirmGen, cerr)
		}
	}
	if gate := sess.Gate(); gate != nil {
		gate.Open()
	}
	if cfg.armStageB != nil {
		cfg.armStageB()
	}
	confirmMsg := assistantwire.ManagerHandover{
		Phase:      assistantwire.HandoverPhaseConfirmed,
		Epoch:      confirmedLease.Epoch,
		Generation: generation,
	}
	if cfg.notifyHub != nil {
		if herr := cfg.notifyHub(ctx, confirmMsg); herr != nil {
			cfg.logf("handover confirm notice to hub (epoch %d): %v; closing probation socket to force non-probation reconnect", confirmedLease.Epoch, herr)
			if cfg.closeProbationConn != nil {
				cfg.closeProbationConn()
			}
		}
	}
	if cfg.notifyNodes != nil {
		cfg.notifyNodes(ctx, confirmMsg)
	}
	return &ChildStageAResult{
		session:    sess,
		generation: generation,
		epoch:      confirmedLease.Epoch,
		confirmed:  true,
	}, nil
}

// MainLeaseStart describes the writer-lease startup mode returned by StartMainWriterLeaseSession.
type MainLeaseStart struct {
	session     *WriterLeaseSession
	handoverGen int64
	inProbation bool
	takeBack    bool
}

func (m MainLeaseStart) Session() *WriterLeaseSession { return m.session }
func (m MainLeaseStart) HandoverGen() int64           { return m.handoverGen }
func (m MainLeaseStart) InProbation() bool            { return m.inProbation }
func (m MainLeaseStart) TakeBack() bool               { return m.takeBack }

// StartMainWriterLeaseSession starts a manager process's writer lease session, honoring
// PERSONA_MANAGER_HOT_HANDOVER + PERSONA_MANAGER_HANDOVER one-shot when explicitly enabled:
//   - Flag off (default) or no handover env: standard StartWriterLeaseSession (zero behavior change).
//   - Consumes and unsets PERSONA_MANAGER_HANDOVER immediately so no restart can crash-loop on stale specs.
//   - Missing/settled/corrupt tokens or expired handover window cleanly fall back to standard StartWriterLeaseSession.
//   - <G+1>: adopts probation lease (e->e+1, probation=true), enables audited overlay, engages ProbationEnforced.
//   - <G+1>:takeback: reclaims lease via TakeBackManagerWriterLease FIRST (leaving MarkRolledBack for after Class-C restore).
func StartMainWriterLeaseSession(
	ctx context.Context,
	store HandoverLeaseStore,
	handoverStore writerlease.HandoverStore,
	holder string,
	ttl, retry, releaseTimeout time.Duration,
	onLost func(),
	logf func(string, ...any),
) (MainLeaseStart, error) {
	rawSpec := strings.TrimSpace(os.Getenv(assistantwire.EnvManagerHandover))
	if rawSpec != "" {
		_ = os.Unsetenv(assistantwire.EnvManagerHandover)
	}
	fallback := func() (MainLeaseStart, error) {
		sess, err := StartWriterLeaseSession(ctx, store, holder, ttl, retry, releaseTimeout, onLost, logf)
		return MainLeaseStart{session: sess}, err
	}
	if !assistantwire.HotHandoverEnabled() || rawSpec == "" {
		return fallback()
	}
	gen, takeBack, ok := assistantwire.ParseHandoverSpec(rawSpec)
	if !ok {
		return fallback()
	}
	var reg writerlease.HandoverRegistry
	succTok, tbTok, _, rolledBack, confirmed, found, err := reg.ReadHandoverTokens(db.Control(ctx), handoverStore, gen)
	if err != nil && !errors.Is(err, writerlease.ErrHandoverCorrupt) {
		return MainLeaseStart{}, fmt.Errorf("handover startup (gen %d): %w", gen, err)
	}
	if !found || confirmed || rolledBack || errors.Is(err, writerlease.ErrHandoverCorrupt) {
		if logf != nil {
			logf("handover startup (gen %d): token record unavailable/settled (found=%v confirmed=%v rolled_back=%v); falling back to normal writer lease acquire", gen, found, confirmed, rolledBack)
		}
		return fallback()
	}
	if takeBack {
		if strings.TrimSpace(tbTok) == "" {
			if logf != nil {
				logf("handover takeback (gen %d): empty takeback token; falling back to normal writer lease acquire", gen)
			}
			return fallback()
		}
		tbStarted := time.Now()
		tbLease, err := store.TakeBackManagerWriterLease(db.Control(ctx), holder, tbTok, ttl)
		if errors.Is(err, db.ErrWriterLeaseLost) {
			if logf != nil {
				logf("handover takeback (gen %d): lease window unavailable (%v); falling back to normal writer lease acquire", gen, err)
			}
			return fallback()
		}
		if err != nil {
			return MainLeaseStart{}, fmt.Errorf("handover takeback writer lease: %w", err)
		}
		sess := StartAdoptedWriterLeaseSession(ctx, store, tbLease, false, ttl, releaseTimeout, onLost, logf)
		sess.SwapLeaseAndRefreshAt(tbLease, tbStarted, true)
		return MainLeaseStart{session: sess, handoverGen: gen, takeBack: true}, nil
	}
	if strings.TrimSpace(succTok) == "" {
		if logf != nil {
			logf("handover adopt (gen %d): empty successor token; falling back to normal writer lease acquire", gen)
		}
		return fallback()
	}
	adoptTTL := max(ttl, DefaultHandoverProbationTTL)
	probLease, err := store.AdoptManagerWriterLease(db.Control(ctx), holder, succTok, adoptTTL)
	if errors.Is(err, db.ErrWriterLeaseLost) {
		if logf != nil {
			logf("handover adopt (gen %d): handover window expired or lost (%v); falling back to normal writer lease acquire", gen, err)
		}
		return fallback()
	}
	if err != nil {
		return MainLeaseStart{}, fmt.Errorf("handover adopt writer lease: %w", err)
	}
	store.EnableProbationOverlay(DefaultProbationOverlayKeys()...)
	sess := StartAdoptedWriterLeaseSession(ctx, store, probLease, true, ttl, releaseTimeout, onLost, logf)
	sess.SetSkipRelease(true)
	return MainLeaseStart{session: sess, handoverGen: gen, inProbation: true}, nil
}

// FinishTakeBackSnapshot marks generation gen rolled back using a fresh short-timeout fenced context
// AFTER Class-C snapshot restoration has completed under the reclaimed TakeBack writer lease.
func FinishTakeBackSnapshot(store writerlease.HandoverStore, gen int64, logf func(string, ...any)) {
	if store == nil || gen <= 0 {
		return
	}
	var reg writerlease.HandoverRegistry
	markHandoverRolledBack(func(ctx context.Context, g int64) error {
		return reg.MarkRolledBack(ctx, store, g)
	}, gen, logf)
}

// SettleMainHandoverRestore restores Class-C snapshots at manager startup and enforces Stage-A / TakeBack
// verification invariants before the manager begins serving:
//   - inProbation: requires restore to succeed and match handoverGen (when handoverGen > 0); on any failure,
//     disables the probation overlay, fences SideEffectGate, marks sess SkipRelease (preserving the probation
//     lease row for parent TakeBack), leaves assistant.handover untouched for replay, and returns an error.
//   - isTakeBack: requires restore to succeed and match handoverGen (when handoverGen > 0); on any failure,
//     skips FinishTakeBackSnapshot so assistant.handover stays un-rolled-back and replayable, logs clearly,
//     and returns an error. On success, calls FinishTakeBackSnapshot to mark rolled_back and wipe tokens.
//   - Normal startup (!inProbation && !isTakeBack): preserves fail-open behavior (logs restore errors without
//     failing startup; confirms restored generation when non-probation).
func SettleMainHandoverRestore(
	ctx context.Context,
	store HandoverLeaseStore,
	handoverStore writerlease.HandoverStore,
	sess *WriterLeaseSession,
	leaseStart MainLeaseStart,
	restore func(context.Context) (int64, error),
	confirm func(context.Context, int64) error,
	logf func(string, ...any),
) (int64, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	inProbation := leaseStart.InProbation()
	isTakeBack := leaseStart.TakeBack()
	handoverGen := leaseStart.HandoverGen()

	abortProbation := func(cause error) (int64, error) {
		if store != nil {
			store.DisableProbationOverlay()
		}
		if sess != nil {
			if g := sess.Gate(); g != nil {
				g.Fence("probation_restore_failed")
			}
			sess.PauseRenewal()
			sess.SetSkipRelease(true)
		}
		return 0, cause
	}

	var gen int64
	var rerr error
	if restore != nil {
		gen, rerr = restore(ctx)
	}

	if inProbation {
		if rerr != nil {
			logf("handover probation snapshot restore failed (generation %d): %v; aborting Stage A", handoverGen, rerr)
			return abortProbation(fmt.Errorf("%w: restore snapshot (generation %d): %w", ErrHandoverStageAVerifyFailed, handoverGen, rerr))
		}
		if handoverGen > 0 && gen != handoverGen {
			logf("handover probation snapshot generation mismatch (got %d, want %d); aborting Stage A", gen, handoverGen)
			return abortProbation(fmt.Errorf("%w: restore snapshot generation mismatch: got %d, want %d", ErrHandoverStageAVerifyFailed, gen, handoverGen))
		}
		if gen > 0 {
			logf("handover snapshot restored (generation %d)", gen)
		}
		return gen, nil
	}

	if isTakeBack {
		if rerr != nil {
			logf("handover takeback snapshot restore failed (generation %d): %v; preserving snapshot for recovery", handoverGen, rerr)
			return 0, fmt.Errorf("handover takeback restore snapshot (generation %d): %w", handoverGen, rerr)
		}
		if handoverGen > 0 && gen != handoverGen {
			logf("handover takeback snapshot generation mismatch (got %d, want %d); preserving snapshot for recovery", gen, handoverGen)
			return 0, fmt.Errorf("handover takeback restore snapshot generation mismatch: got %d, want %d", gen, handoverGen)
		}
		if gen > 0 {
			logf("handover snapshot restored (generation %d)", gen)
		}
		FinishTakeBackSnapshot(handoverStore, handoverGen, logf)
		return gen, nil
	}

	if rerr != nil {
		logf("handover snapshot restore skipped: %v", rerr)
		return 0, nil
	}
	if gen > 0 {
		logf("handover snapshot restored (generation %d)", gen)
		if store == nil || store.WriterLease() == nil || !store.WriterLease().Probation {
			if confirm != nil {
				if cerr := confirm(ctx, gen); cerr != nil {
					logf("handover snapshot confirm (generation %d): %v", gen, cerr)
				}
			}
		}
	}
	return gen, nil
}

// NotifyTakeBackAborted notifies Hub and Nodes that a taken-back child manager is active at sess's epoch
// so any active Hub/Node handover hold immediately resumes buffered traffic with zero 503s.
func NotifyTakeBackAborted(
	ctx context.Context,
	sess *WriterLeaseSession,
	gen int64,
	notifyHub func(context.Context, assistantwire.ManagerHandover) error,
	notifyNodes func(context.Context, assistantwire.ManagerHandover) int,
	logf func(string, ...any),
) {
	if sess == nil {
		return
	}
	lease := sess.Handle().Current()
	if lease == nil || lease.Epoch <= 0 {
		return
	}
	msg := assistantwire.ManagerHandover{
		Phase:      assistantwire.HandoverPhaseAborted,
		Epoch:      lease.Epoch,
		Generation: gen,
		Reason:     "child_takeback",
	}
	nctx, cancel := context.WithTimeout(ctx, DefaultHandoverTakeBackTimeout)
	defer cancel()
	if notifyHub != nil {
		if err := notifyHub(nctx, msg); err != nil && logf != nil {
			logf("handover takeback abort notice to hub (epoch %d): %v", lease.Epoch, err)
		}
	}
	if notifyNodes != nil {
		notifyNodes(nctx, msg)
	}
}

// ConfirmMainProbation verifies Stage-A invariants, commits ConfirmManagerWriterLease (flushing
// the probation overlay in one Postgres tx), confirms the Class-C snapshot, opens SideEffectGate,
// and notifies Hub + Nodes with manager.handover {phase: "confirmed"}. If DB Confirm succeeds but
// notifyHub fails, closeProbationConn is invoked so bus.Client immediately reconnects non-probation
// instead of leaving a zombie ping-only probation socket.
func ConfirmMainProbation(
	ctx context.Context,
	store HandoverLeaseStore,
	sess *WriterLeaseSession,
	handoverGen int64,
	restoredGen int64,
	confirmSnapshot func(context.Context, int64) error,
	notifyHub func(context.Context, assistantwire.ManagerHandover) error,
	closeProbationConn func(),
	notifyNodes func(context.Context, assistantwire.ManagerHandover) int,
	logf func(string, ...any),
) error {
	if sess == nil || store == nil {
		return ErrHandoverNoActiveLease
	}
	abort := func(cause error) error {
		store.DisableProbationOverlay()
		if g := sess.Gate(); g != nil {
			g.Fence("probation_confirm_failed")
		}
		sess.PauseRenewal()
		sess.SetSkipRelease(true)
		return cause
	}
	probLease := sess.Handle().Current()
	if probLease == nil {
		return abort(ErrHandoverNoActiveLease)
	}
	if !probLease.Probation {
		return nil
	}
	if handoverGen > 0 && restoredGen != handoverGen {
		return abort(fmt.Errorf("%w: handover snapshot generation %d not restored (got %d)", ErrHandoverStageAVerifyFailed, handoverGen, restoredGen))
	}
	if g := sess.Gate(); g != nil && g.BypassCount() > 0 {
		return abort(fmt.Errorf("%w: observed %d SideEffectGate bypass(es)", ErrHandoverStageAVerifyFailed, g.BypassCount()))
	}
	cctx, cancel := context.WithTimeout(db.Control(ctx), DefaultHandoverChildConfirmTimeout)
	defer cancel()
	if err := store.ConfirmManagerWriterLease(cctx, probLease, nil); err != nil {
		return abort(fmt.Errorf("confirm manager writer lease: %w", err))
	}
	confirmed := *probLease
	confirmed.Probation = false
	sess.SwapLeaseAndRefreshAt(&confirmed, time.Time{}, false)
	sess.SetSkipRelease(false)
	gen := restoredGen
	if gen <= 0 {
		gen = handoverGen
	}
	if confirmSnapshot != nil && gen > 0 {
		if err := confirmSnapshot(cctx, gen); err != nil && logf != nil {
			logf("handover snapshot confirm (generation %d): %v", gen, err)
		}
	}
	if g := sess.Gate(); g != nil {
		g.Open()
	}
	msg := assistantwire.ManagerHandover{
		Phase:      assistantwire.HandoverPhaseConfirmed,
		Epoch:      confirmed.Epoch,
		Generation: handoverGen,
	}
	if notifyHub != nil {
		if err := notifyHub(cctx, msg); err != nil {
			if logf != nil {
				logf("handover confirm notice to hub (epoch %d): %v; closing probation socket to force non-probation reconnect", confirmed.Epoch, err)
			}
			if closeProbationConn != nil {
				closeProbationConn()
			}
		}
	}
	if notifyNodes != nil {
		notifyNodes(cctx, msg)
	}
	return nil
}

// HandoverController coordinates live manager.handover.prepare and manager.handover.abort RPCs
// (child mode) as well as parent-side state tracking on shutdown.
type HandoverController struct {
	coord    *HandoverCoordinator
	mu       sync.Mutex
	prepared *PreparedHandover
}

// NewHandoverController wraps coord for live bus RPC handling.
func NewHandoverController(coord *HandoverCoordinator) *HandoverController {
	return &HandoverController{coord: coord}
}

// Coordinator returns the underlying HandoverCoordinator.
func (c *HandoverController) Coordinator() *HandoverCoordinator {
	if c == nil {
		return nil
	}
	return c.coord
}

// Prepared reports whether a hot handover is currently prepared and waiting for successor adoption.
func (c *HandoverController) Prepared() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	ok := c.prepared != nil
	c.mu.Unlock()
	return ok
}

// HandlePrepare runs FreezeAndPrepare and caches the PreparedHandover for potential TakeBack on switch failure.
func (c *HandoverController) HandlePrepare(ctx context.Context, _ assistantwire.ManagerHandoverPrepareRequest) (assistantwire.ManagerHandoverPrepareReply, error) {
	if c == nil || c.coord == nil {
		return assistantwire.ManagerHandoverPrepareReply{}, ErrHotHandoverDisabled
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.prepared != nil {
		return assistantwire.ManagerHandoverPrepareReply{
			OK:                true,
			Generation:        c.prepared.generation,
			FromEpoch:         c.prepared.fromEpoch,
			ExpectedNextEpoch: c.prepared.expectedNextEpoch,
		}, nil
	}
	prep, err := c.coord.FreezeAndPrepare(ctx)
	if err != nil {
		return assistantwire.ManagerHandoverPrepareReply{}, err
	}
	c.prepared = prep
	if c.coord.session != nil {
		c.coord.session.SetSkipRelease(true)
	}
	return assistantwire.ManagerHandoverPrepareReply{
		OK:                true,
		Generation:        prep.generation,
		FromEpoch:         prep.fromEpoch,
		ExpectedNextEpoch: prep.expectedNextEpoch,
	}, nil
}

// HandleAbort executes TakeBack for the cached PreparedHandover when the Hub slot switch fails before cutover.
func (c *HandoverController) HandleAbort(ctx context.Context, req assistantwire.ManagerHandoverAbortRequest) (assistantwire.ManagerHandoverAbortReply, error) {
	if c == nil || c.coord == nil {
		return assistantwire.ManagerHandoverAbortReply{}, ErrHotHandoverDisabled
	}
	c.mu.Lock()
	prep := c.prepared
	if prep != nil && (req.Generation <= 0 || prep.generation == req.Generation) {
		c.prepared = nil
	} else {
		prep = nil
	}
	c.mu.Unlock()
	if prep == nil {
		return assistantwire.ManagerHandoverAbortReply{OK: false}, nil
	}
	if c.coord.session != nil {
		c.coord.session.SetSkipRelease(false)
	}
	tbLease, err := c.coord.TakeBack(ctx, prep, req.Reason)
	if err != nil {
		return assistantwire.ManagerHandoverAbortReply{}, err
	}
	return assistantwire.ManagerHandoverAbortReply{OK: true, Epoch: tbLease.Epoch}, nil
}

// WaitAtomicZero polls counter until it reaches 0 or ctx expires (used by HandoverCoordinator drainers).
func WaitAtomicZero(ctx context.Context, counter *atomic.Int64) bool {
	if counter == nil || counter.Load() <= 0 {
		return true
	}
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if counter.Load() <= 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return counter.Load() <= 0
		case <-tick.C:
		}
	}
}

// StageBGate coordinates Stage-A probation readiness before releasing Stage-B startup work.
type StageBGate struct {
	ch   chan struct{}
	once sync.Once
}

// NewStageBGate allocates a StageBGate when enabled is true (nil when not in probation).
func NewStageBGate(enabled bool) *StageBGate {
	if !enabled {
		return nil
	}
	return &StageBGate{ch: make(chan struct{})}
}

func (g *StageBGate) InProbation() bool {
	if g == nil {
		return false
	}
	select {
	case <-g.ch:
		return false
	default:
		return true
	}
}

func (g *StageBGate) Wait(ctx context.Context) bool {
	if g == nil {
		return true
	}
	select {
	case <-g.ch:
		return true
	case <-ctx.Done():
		return false
	}
}

func (g *StageBGate) MarkReady(onReady func()) {
	if g == nil {
		return
	}
	g.once.Do(func() {
		close(g.ch)
		if onReady != nil {
			onReady()
		}
	})
}

func (g *StageBGate) Chan() <-chan struct{} {
	if g == nil {
		return nil
	}
	return g.ch
}

// SendManagerHandover sends manager.handover over call and validates OK (and Held for begin).
func SendManagerHandover(ctx context.Context, call func(context.Context, string, any, any) error, msg assistantwire.ManagerHandover) error {
	var reply assistantwire.ManagerHandoverReply
	if err := call(ctx, assistantwire.MethodManagerHandover, msg, &reply); err != nil {
		return err
	}
	if !reply.OK {
		return fmt.Errorf("hub rejected manager.handover phase=%s epoch=%d", msg.Phase.String(), msg.Epoch)
	}
	if msg.Phase.IsBegin() && !reply.Held {
		return fmt.Errorf("hub did not enter hold for manager.handover phase=%s epoch=%d", msg.Phase.String(), msg.Epoch)
	}
	return nil
}

// HandleHandoverControlRPC dispatches manager.handover.prepare / manager.handover.abort without counting as user traffic.
func HandleHandoverControlRPC(ctrl *HandoverController, ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	switch method {
	case assistantwire.MethodManagerHandoverPrepare:
		var p assistantwire.ManagerHandoverPrepareRequest
		if len(params) > 0 && json.Unmarshal(params, &p) != nil {
			return nil, true, &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": invalid params"}
		}
		out, err := ctrl.HandlePrepare(ctx, p)
		return out, true, err
	case assistantwire.MethodManagerHandoverAbort:
		var p assistantwire.ManagerHandoverAbortRequest
		if len(params) > 0 && json.Unmarshal(params, &p) != nil {
			return nil, true, &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": invalid params"}
		}
		out, err := ctrl.HandleAbort(ctx, p)
		return out, true, err
	default:
		return nil, false, nil
	}
}

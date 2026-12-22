package main

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type drainPhase int32

const (
	drainActive drainPhase = iota
	drainDraining
	drainDrained
)

func (p drainPhase) String() string {
	switch p {
	case drainDraining:
		return "draining"
	case drainDrained:
		return "drained"
	default:
		return "active"
	}
}

type drainRunKind int32

const (
	drainRunNone drainRunKind = iota
	drainRunDaily
	drainRunWeekly
	drainRunBackfill
	drainRunSynth
	drainRunOverview
	drainRunOther
)

func drainRunKindFrom(kind string) drainRunKind {
	switch {
	case kind == "daily":
		return drainRunDaily
	case kind == "weekly":
		return drainRunWeekly
	case kind == "backfill":
		return drainRunBackfill
	case kind == "synth":
		return drainRunSynth
	case strings.HasPrefix(kind, kindOverview):
		return drainRunOverview
	case kind != "":
		return drainRunOther
	default:
		return drainRunNone
	}
}

func (k drainRunKind) token() string {
	switch k {
	case drainRunDaily:
		return "daily"
	case drainRunWeekly:
		return "weekly"
	case drainRunBackfill:
		return "backfill"
	case drainRunSynth:
		return "synth"
	case drainRunOverview:
		return "overview"
	case drainRunOther:
		return "pass"
	default:
		return ""
	}
}

const (
	drainDefaultWaitWindow = 2 * time.Second
	drainMaxInitialWait    = 2 * time.Second
	drainPollInterval      = 5 * time.Millisecond
)

// drainController coordinates the top-level platform extension drain protocol
// ("drain" / "status" / "resume") with lock-free status snapshots and monotonic
// epoch ordering.
//
// Lock ordering discipline:
//   - transMu serializes drain/resume state transitions and their subsystem cancel/pause/resume
//     side effects (outermost drain lock; never acquired by action="status", runDrainConvergeMonitor,
//     or any subsystem worker).
//   - mu is a strict leaf lock protecting only transition metadata (reason, startedAt,
//     closed, convergeActive, convergeEpoch, convergeCh).
//   - Never acquire a.mu, st.Lock(), st.saveMu, histMu, pubMu, or wait on any
//     WaitGroup while holding drainController.mu.
//   - action="status" takes zero locks and reads only atomic state.
type drainController struct {
	phase atomic.Int32  // drainPhase
	epoch atomic.Uint64 // monotonic state-transition epoch (defends against out-of-order drain/resume)

	// Lock-free worker & write-path counters for zero-lock status polling.
	inFlightWrites   atomic.Int32
	activeRun        atomic.Int32
	activeRunKind    atomic.Int32 // drainRunKind enum (fixed vocabulary, never free text)
	activeTick       atomic.Int32
	activeFast       atomic.Int32
	activeHist       atomic.Int32
	activePub        atomic.Int32
	activeWarm       atomic.Int32
	activeForget     atomic.Int32
	activeShown      atomic.Int32
	activeDirty      atomic.Int32
	activeReclaim    atomic.Int32
	activeRBJobs     atomic.Int32
	activeDelta      atomic.Int32
	activeWirePlaces atomic.Int32
	activeBoot       atomic.Int32
	histFlushing     atomic.Bool

	// transMu serializes beginDrain and handleDrainResume side effects so an older
	// drain call cannot overwrite or cancel subsystem state after a newer resume.
	transMu sync.Mutex

	mu             sync.Mutex
	closed         bool
	reason         string
	startedAt      time.Time
	convergeActive bool
	convergeEpoch  uint64
	convergeCh     chan struct{}

	// flushWG tracks active background drain convergence / history-flush monitors
	// so Close() strictly serializes before closing the store.
	flushWG sync.WaitGroup
}

func sanitizeDrainReason(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "cutover":
		return "cutover"
	case "manager_shutdown":
		return "manager_shutdown"
	case "legacy_event":
		return "legacy_event"
	case "drain_background":
		return "drain_background"
	case "":
		return ""
	default:
		return "other"
	}
}

// isDraining reports whether the extension is currently draining or drained.
// Lock-free and safe from any goroutine or lock context.
func (a *app) isDraining() bool {
	if a == nil {
		return false
	}
	p := drainPhase(a.drain.phase.Load())
	return p == drainDraining || p == drainDrained
}

// isDrainingOrClosed reports whether new background work should be withheld.
func (a *app) isDrainingOrClosed() bool {
	if a == nil {
		return true
	}
	return a.isDraining() || a.closing.Load() || a.isClosed()
}

// syncDrainingFlag keeps the legacy a.draining bool (guarded by a.mu) consistent with
// the atomic drainController phase without nesting drain.mu and a.mu.
func (a *app) syncDrainingFlag() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.draining = drainPhase(a.drain.phase.Load()) != drainActive
	a.mu.Unlock()
}

// beginWrite tracks an in-flight synchronous write-type inbound RPC/Event so drain
// never reports SafeToCutover=true while a foreground write is persisting.
func (a *app) beginWrite() func() {
	if a == nil {
		return func() {}
	}
	a.drain.inFlightWrites.Add(1)
	return sync.OnceFunc(func() {
		a.drain.inFlightWrites.Add(-1)
	})
}

func (a *app) storeInFlightSaves() int32 {
	if a == nil || a.c == nil || a.c.St == nil {
		return 0
	}
	return a.c.St.InFlightSaves()
}

func (a *app) storeSplitSwapping() bool {
	if a == nil || a.c == nil || a.c.St == nil {
		return false
	}
	return a.c.St.SplitSwapping()
}

func (a *app) dailyCommitting() bool {
	if a == nil || a.c == nil {
		return false
	}
	return a.c.DailyCommitting()
}

func (a *app) dailyDrainEstimateMS() int64 {
	if a == nil || a.c == nil {
		return 0
	}
	return a.c.DailyDrainEstimateMS()
}

func (a *app) activeWorkerSnapshot() (tokens []string, total int32) {
	if a == nil {
		return nil, 0
	}
	if n := a.drain.activeRun.Load(); n > 0 {
		total += n
		tok := drainRunKind(a.drain.activeRunKind.Load()).token()
		if tok == "" {
			tok = "pass"
		}
		tokens = append(tokens, tok)
	}
	if n := a.drain.activeFast.Load(); n > 0 {
		total += n
		tokens = append(tokens, "fast")
	}
	if n := a.drain.activeHist.Load(); n > 0 {
		total += n
		tokens = append(tokens, "hist")
	}
	if a.splitMigActive.Load() {
		total++
		tokens = append(tokens, "split")
	}
	if n := a.drain.activePub.Load(); n > 0 {
		total += n
		tokens = append(tokens, "pub")
	}
	if n := a.drain.activeWarm.Load(); n > 0 {
		total += n
		tokens = append(tokens, "warm")
	}
	if n := a.drain.activeForget.Load(); n > 0 {
		total += n
		tokens = append(tokens, "forget")
	}
	if n := a.drain.activeShown.Load(); n > 0 {
		total += n
		tokens = append(tokens, "shown")
	}
	if n := a.drain.activeDirty.Load(); n > 0 {
		total += n
		tokens = append(tokens, "dirty")
	}
	if n := a.drain.activeReclaim.Load(); n > 0 {
		total += n
		tokens = append(tokens, "reclaim")
	}
	if n := a.drain.activeRBJobs.Load(); n > 0 {
		total += n
		tokens = append(tokens, "rbjobs")
	}
	if n := a.drain.activeDelta.Load(); n > 0 {
		total += n
		tokens = append(tokens, "delta")
	}
	if n := a.drain.activeWirePlaces.Load(); n > 0 {
		total += n
		tokens = append(tokens, "wireplaces")
	}
	if n := a.drain.activeBoot.Load(); n > 0 {
		total += n
		tokens = append(tokens, "boot")
	}
	if n := a.drain.activeTick.Load(); n > 0 {
		total += n
		tokens = append(tokens, "tick")
	}
	return tokens, total
}

// drainStatusSnapshot builds a strictly lock-free, side-effect-free wire.DrainResult.
// Detail emits only fixed structured ASCII tokens and integer counters.
func (a *app) drainStatusSnapshot() wire.DrainResult {
	if a == nil {
		return wire.DrainResult{Drained: true, SafeToCutover: true, Detail: "phase=drained"}
	}
	phase := drainPhase(a.drain.phase.Load())
	saves := a.storeInFlightSaves()
	swapping := a.storeSplitSwapping()
	writes := a.drain.inFlightWrites.Load()
	dailyCommit := a.dailyCommitting()
	histFlush := a.drain.histFlushing.Load()
	closing := a.closing.Load()
	activeTokens, activeCount := a.activeWorkerSnapshot()

	committing := saves > 0 || swapping || dailyCommit || histFlush
	drained := phase == drainDrained && !committing && writes == 0 && activeCount == 0
	safe := drained && !committing && writes == 0

	var est int64
	if !safe {
		switch {
		case committing:
			est = 500
			if swapping && est < 1000 {
				est = 1000
			}
			if d := a.dailyDrainEstimateMS(); d > est {
				est = d
			}
			if activeCount > 0 && est < 1500 {
				est = 1500
			}
		case activeCount > 0 || writes > 0:
			est = 1500
			if d := a.dailyDrainEstimateMS(); d > est {
				est = d
			}
		case phase == drainDraining:
			est = 250
		default:
			est = 500
		}
	}

	var b strings.Builder
	b.WriteString("phase=")
	if closing {
		b.WriteString("closing")
	} else {
		b.WriteString(phase.String())
	}
	if len(activeTokens) > 0 {
		b.WriteString(" active=")
		b.WriteString(strings.Join(activeTokens, ","))
	}
	if saves > 0 {
		fmt.Fprintf(&b, " saves=%d", saves)
	}
	if swapping {
		b.WriteString(" swap=1")
	}
	if writes > 0 {
		fmt.Fprintf(&b, " writes=%d", writes)
	}
	if dailyCommit {
		b.WriteString(" daily_commit=1")
	}
	if histFlush {
		b.WriteString(" hist_flush=1")
	}

	return wire.DrainResult{
		Drained:          drained,
		SafeToCutover:    safe,
		Committing:       committing,
		EstimatedDrainMS: int(est),
		Detail:           b.String(),
	}
}

// handleDrain implements ext.Program.Drain for the top-level "drain" RPC protocol.
func (a *app) handleDrain(ctx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
	if a == nil {
		return wire.DrainResult{Drained: true, SafeToCutover: true, Detail: "phase=drained"}, nil
	}
	if !req.Action.Valid() || req.TimeoutMS < 0 {
		return wire.DrainResult{}, &ext.Error{Code: "invalid_params", Message: "invalid drain request"}
	}
	switch req.Action {
	case wire.DrainActionStatus:
		return a.drainStatusSnapshot(), nil
	case wire.DrainActionResume:
		return a.handleDrainResume()
	case wire.DrainActionDrain:
		return a.handleDrainStart(ctx, req)
	default:
		return wire.DrainResult{}, &ext.Error{Code: "invalid_params", Message: "invalid drain action"}
	}
}

func (a *app) handleDrainStart(ctx context.Context, req wire.DrainParams) (wire.DrainResult, error) {
	// Idempotent fast return when already fully drained with no active commits or writes.
	if drainPhase(a.drain.phase.Load()) == drainDrained {
		snap := a.drainStatusSnapshot()
		if snap.Drained && snap.SafeToCutover {
			return snap, nil
		}
	}

	waitCh := a.beginDrain(req.Reason)
	if waitCh == nil {
		return a.drainStatusSnapshot(), nil
	}

	wait := drainDefaultWaitWindow
	if req.TimeoutMS > 0 {
		maxWaitMS := int(drainMaxInitialWait / time.Millisecond)
		ms := req.TimeoutMS
		if ms > maxWaitMS {
			ms = maxWaitMS
		}
		reqWait := time.Duration(ms) * time.Millisecond
		if reqWait < wait {
			wait = reqWait
		}
	}
	if wait > drainMaxInitialWait {
		wait = drainMaxInitialWait
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	if ctx != nil {
		select {
		case <-waitCh:
		case <-timer.C:
		case <-ctx.Done():
		}
	} else {
		select {
		case <-waitCh:
		case <-timer.C:
		}
	}
	// Never return an RPC error when bounded initial wait expires; the host polls status every 250ms.
	return a.drainStatusSnapshot(), nil
}

// beginDrain transitions the controller into drainDraining, cancels all interruptible background
// computations, pauses timers/workers without permanently closing them, and ensures a decoupled
// convergence monitor goroutine is running for the current epoch.
func (a *app) beginDrain(reason string) <-chan struct{} {
	a.drain.transMu.Lock()
	defer a.drain.transMu.Unlock()

	var (
		ep           uint64
		waitCh       chan struct{}
		startMonitor bool
	)

	a.drain.mu.Lock()
	if a.drain.closed || a.closing.Load() {
		a.drain.mu.Unlock()
		return nil
	}
	curPhase := drainPhase(a.drain.phase.Load())
	if curPhase != drainDraining {
		ep = a.drain.epoch.Add(1)
		a.drain.phase.Store(int32(drainDraining))
		a.drain.reason = sanitizeDrainReason(reason)
		a.drain.startedAt = time.Now()
	} else {
		ep = a.drain.epoch.Load()
		if a.drain.reason == "" {
			a.drain.reason = sanitizeDrainReason(reason)
		}
	}
	if a.drain.convergeActive && a.drain.convergeEpoch == ep && a.drain.convergeCh != nil {
		waitCh = a.drain.convergeCh
	} else {
		waitCh = make(chan struct{})
		a.drain.convergeCh = waitCh
		a.drain.convergeEpoch = ep
		a.drain.convergeActive = true
		startMonitor = true
		a.drain.flushWG.Add(1)
	}
	a.drain.mu.Unlock()

	if a.drain.epoch.Load() == ep && a.isDraining() {
		a.syncDrainingFlag()

		// Cancel all interruptible background computations immediately (outside drain.mu).
		a.cancelRun()
		a.cancelFast()
		a.cancelTick()
		a.cancelHistory()
		a.cancelRulebookJobsForDrain()
		a.cancelStateSplitMigration()
		a.cancelBoot()

		// Pause timers and resumable background workers without permanently closing channels/flags.
		a.pausePublishForDrain()
		a.pauseForgetForDrain()
		a.pauseIdleReclaimForDrain()
		a.pauseLiveDeltaForDrain()
		a.pauseWirePlacesForDrain()
	}

	if startMonitor {
		go a.runDrainConvergeMonitor(ep, waitCh)
	}
	return waitCh
}

func (a *app) runDrainConvergeMonitor(ep uint64, doneCh chan struct{}) {
	defer a.drain.flushWG.Done()
	defer close(doneCh)
	defer func() {
		a.drain.mu.Lock()
		if a.drain.convergeEpoch == ep {
			a.drain.convergeActive = false
		}
		a.drain.mu.Unlock()
	}()

	if a.drain.epoch.Load() != ep || a.closing.Load() {
		return
	}

	// Wait for all managed background workers to wind down using lock-free atomic counters
	// rather than WaitGroup.Wait so a concurrent action="resume" restarting a worker (WG.Add)
	// can never race with this monitor.
	histFlushed := false
	wireBarrierChecked := false
	for {
		if a.drain.epoch.Load() != ep || a.closing.Load() {
			return
		}
		_, activeCount := a.activeWorkerSnapshot()
		if activeCount == 0 {
			if !wireBarrierChecked {
				a.waitWirePlacesSaveBarrier()
				wireBarrierChecked = true
				if a.drain.epoch.Load() != ep || a.closing.Load() {
					return
				}
			}
			if !histFlushed {
				// Flush staged history entries after history workers have drained, guarded by Store.inFlightSaves.
				a.flushHistoryOnDrain()
				histFlushed = true
				if a.drain.epoch.Load() != ep || a.closing.Load() {
					return
				}
				continue
			}
			if a.storeInFlightSaves() == 0 &&
				!a.storeSplitSwapping() &&
				a.drain.inFlightWrites.Load() == 0 &&
				!a.dailyCommitting() &&
				!a.drain.histFlushing.Load() {
				a.drain.mu.Lock()
				_, recheckActive := a.activeWorkerSnapshot()
				ready := a.drain.epoch.Load() == ep &&
					!a.drain.closed &&
					!a.closing.Load() &&
					a.storeInFlightSaves() == 0 &&
					!a.storeSplitSwapping() &&
					a.drain.inFlightWrites.Load() == 0 &&
					!a.dailyCommitting() &&
					!a.drain.histFlushing.Load() &&
					recheckActive == 0
				if ready {
					a.drain.phase.CompareAndSwap(int32(drainDraining), int32(drainDrained))
					a.drain.mu.Unlock()
					return
				}
				a.drain.mu.Unlock()
				if a.drain.epoch.Load() != ep || a.closing.Load() {
					return
				}
			}
		}
		time.Sleep(drainPollInterval)
	}
}

func (a *app) handleDrainResume() (wire.DrainResult, error) {
	a.drain.transMu.Lock()
	defer a.drain.transMu.Unlock()

	a.drain.mu.Lock()
	if a.drain.closed || a.closing.Load() {
		a.drain.mu.Unlock()
		return wire.DrainResult{
			Drained:       false,
			Resumed:       false,
			SafeToCutover: false,
			Detail:        "phase=closing",
		}, &ext.Error{Code: "unavailable", Message: "extension is closing"}
	}
	a.drain.epoch.Add(1)
	a.drain.phase.Store(int32(drainActive))
	a.drain.reason = ""
	a.drain.startedAt = time.Time{}
	a.drain.mu.Unlock()

	// Synchronize legacy a.draining without ever touching user pause_background.
	a.syncDrainingFlag()

	// Restore resumable background workers & deferred timers.
	a.resumeLiveDeltaAfterDrain()
	a.resumePublishAfterDrain()
	a.resumeForgetAfterDrain()
	a.resumeRulebookJobsAfterDrain()
	a.resumePendingShownAndDirtyAfterDrain()
	a.wakeSchedule()

	return wire.DrainResult{
		Drained:       false,
		Resumed:       true,
		SafeToCutover: false,
		Detail:        "phase=active",
	}, nil
}

func (a *app) cancelRun() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.mu.Unlock()
		return
	}
	cancel := a.runCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *app) cancelTick() {
	if a == nil {
		return
	}
	a.mu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.mu.Unlock()
		return
	}
	var cancels []context.CancelFunc
	for k, fn := range a.tickCancels {
		if fn != nil {
			cancels = append(cancels, fn)
		}
		delete(a.tickCancels, k)
	}
	a.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (a *app) cancelBoot() {
	if a == nil {
		return
	}
	a.bootMu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.bootMu.Unlock()
		return
	}
	cancel := a.bootCancel
	a.bootCancel = nil
	a.bootMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *app) wakeSchedule() {
	if a == nil || a.schedWakeCh == nil {
		return
	}
	select {
	case a.schedWakeCh <- struct{}{}:
	default:
	}
}

func (a *app) pausePublishForDrain() {
	if a == nil {
		return
	}
	a.pubMu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.pubMu.Unlock()
		return
	}
	if a.pubTimer != nil {
		a.pubTimer.Stop()
		a.pubTimer = nil
	}
	a.pubMu.Unlock()
}

func (a *app) resumePublishAfterDrain() {
	if a == nil || a.closing.Load() {
		return
	}
	a.pubMu.Lock()
	if a.pubClosed || a.pubRunning || !a.pubDirty || a.pubTimer != nil || a.isDraining() {
		a.pubMu.Unlock()
		return
	}
	delay := a.pubDebounce
	if delay == 0 {
		delay = publishRefreshDebounceDefault
	}
	if delay > 0 {
		a.pubTimer = time.AfterFunc(delay, a.kickPublishWorker)
		a.pubMu.Unlock()
		return
	}
	a.pubRunning = true
	a.pubWG.Add(1)
	a.drain.activePub.Add(1)
	a.pubMu.Unlock()
	go a.runPublishWorker()
}

func (a *app) pauseForgetForDrain() {
	if a == nil {
		return
	}
	a.forgetMu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.forgetMu.Unlock()
		return
	}
	if a.forgetTimer != nil {
		a.forgetTimer.Stop()
		a.forgetTimer = nil
	}
	a.forgetMu.Unlock()
}

func (a *app) resumeForgetAfterDrain() {
	if a == nil || a.readOnly || a.closing.Load() {
		return
	}
	a.forgetMu.Lock()
	if len(a.pendingForget) == 0 || a.flushingForget || a.forgetTimer != nil || a.isDraining() {
		a.forgetMu.Unlock()
		return
	}
	delay := a.forgetDebounce
	if delay <= 0 {
		delay = kbForgottenDebounceDefault
	}
	a.forgetTimer = time.AfterFunc(delay, a.flushForgottenSources)
	a.forgetMu.Unlock()
}

func (a *app) pauseIdleReclaimForDrain() {
	if a == nil {
		return
	}
	a.idleReclaimMu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.idleReclaimMu.Unlock()
		return
	}
	if a.idleReclaimTimer != nil {
		a.idleReclaimTimer.Stop()
		a.idleReclaimTimer = nil
	}
	a.idleReclaimMu.Unlock()
}

func (a *app) cancelRulebookJobsForDrain() {
	if a == nil {
		return
	}
	a.rbJobsMu.Lock()
	if !a.isDraining() && !a.closing.Load() {
		a.rbJobsMu.Unlock()
		return
	}
	cancel := a.rbJobsCancel
	a.rbJobsCancel = nil
	a.rbJobsMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *app) resumeRulebookJobsAfterDrain() {
	if a == nil || a.readOnly || a.member || a.closing.Load() {
		return
	}
	a.rbJobsMu.Lock()
	if a.rbJobsClosed || a.rbJobsCtx == nil || a.rbJobsCtx.Err() != nil {
		a.rbJobsMu.Unlock()
		return
	}
	parentCtx := a.rbJobsCtx
	a.rbJobsMu.Unlock()
	a.startRulebookJobWorker(parentCtx)
}

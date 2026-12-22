package main

import (
	"context"
	"encoding/json"
	"time"
)

const (
	// A completed implicit search is reused across tab switches and repeated page draws. The files it read may
	// change, so the cache is deliberately short-lived.
	backgroundScanTTL = time.Minute
	// Rendering has its own short hub budget. The detached search gets a separate bound and never changes that
	// budget. The deadline publishes a failure even when an uncooperative worker returns only later.
	backgroundScanTimeout = 2 * time.Minute
)

// backgroundScan is one generation of the newest implicit render request. Its result is memory-only: explicit
// LastRun and History remain reserved for searches the user asked to run. started refers to the single physical
// worker slot, not to whether a request is queued behind an uncooperative older worker.
type backgroundScan struct {
	key         string
	generation  uint64
	scan        *State
	prog        SearchProgram
	ctx         context.Context
	cancel      context.CancelFunc
	started     bool
	result      *ExecutionResult
	completedAt time.Time
}

// startBackgroundScan returns immediately with either a fresh cached result or a pending placeholder. Repeated
// renders share one request. Only one physical search runs at a time; replacement requests cancel the oldest work
// and coalesce into the newest queued generation, so an uncooperative worker cannot fan out into unbounded scans.
func (a *app) startBackgroundScan(st *State, prog SearchProgram) *ExecutionResult {
	pending := &ExecutionResult{Program: prog, pending: true}
	scan := st.scanState()
	keyBytes, _ := json.Marshal(struct {
		Program SearchProgram
		State   *State
	}{Program: prog, State: scan})
	key := string(keyBytes)
	now := a.now()

	a.scanMu.Lock()
	if run := a.background; run != nil && run.key == key {
		if run.result != nil && now.Before(run.completedAt.Add(backgroundScanTTL)) {
			result := run.result
			a.scanMu.Unlock()
			return result
		}
		if run.result == nil {
			a.scanMu.Unlock()
			return pending
		}
	}
	if previous := a.background; previous != nil {
		previous.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.backgroundGeneration++
	run := &backgroundScan{
		key: key, generation: a.backgroundGeneration, scan: scan, prog: prog, ctx: ctx, cancel: cancel,
	}
	a.background = run
	if a.running == nil {
		a.startBackgroundLocked(run)
	}
	a.scanMu.Unlock()
	return pending
}

// startBackgroundLocked starts the execution and its supervisor. The two wait-group counts are added while the
// previous worker (if any) still holds a count, so test shutdown waits never race a zero-to-one transition.
func (a *app) startBackgroundLocked(run *backgroundScan) {
	run.started = true
	a.running = run
	timeout := a.scanTimeout
	if timeout <= 0 {
		timeout = backgroundScanTimeout
	}
	ctx, cancel := context.WithTimeout(run.ctx, timeout)
	execDone := make(chan *ExecutionResult, 1)
	a.scans.Add(2)
	go func() {
		defer a.scans.Done()
		// The render request's context is intentionally not inherited: the hub may cancel it as soon as the
		// pending response is delivered. The worker receives only its own cancellable, bounded context.
		execDone <- a.executeForRender(ctx, run.scan, run.prog, a.now())
	}()
	go func() {
		defer a.scans.Done()
		defer cancel()
		select {
		case result := <-execDone:
			if ctx.Err() == context.DeadlineExceeded {
				a.publishBackground(run, &ExecutionResult{Program: run.prog, failed: true})
			} else if ctx.Err() == nil {
				a.publishBackground(run, result)
			}
		case <-ctx.Done():
			if ctx.Err() == context.DeadlineExceeded {
				// Publish now, independently of an uncooperative worker. Its eventual result is discarded below.
				a.publishBackground(run, &ExecutionResult{Program: run.prog, failed: true})
			}
			<-execDone
		}
		a.finishBackground(run)
	}()
}

// publishBackground accepts only the newest generation. A second generation check immediately before invalidation
// narrows the race without holding any lock during a hub call. If explicit search supersedes the run after that
// check, one redundant ui.invalidate may still be sent: it carries no result, and redraw resolves the explicit
// LastRun/current cache, so it cannot restore stale content or overwrite history.
func (a *app) publishBackground(run *backgroundScan, result *ExecutionResult) {
	a.scanMu.Lock()
	current := a.background == run && a.backgroundGeneration == run.generation
	if current {
		run.result = result
		run.completedAt = a.now()
	}
	a.scanMu.Unlock()
	if !current {
		return
	}

	a.mu.Lock()
	hub, before := a.hub, a.beforeInvalidate
	a.mu.Unlock()
	if hub == nil {
		return
	}
	a.scanMu.Lock()
	current = a.background == run && a.backgroundGeneration == run.generation
	a.scanMu.Unlock()
	if !current {
		return
	}
	if before != nil {
		before()
	}
	_ = hub.Invalidate(pageUI)
}

// finishBackground releases the physical slot only after the worker has actually returned. A timed-out visible
// failure can therefore coexist with an old worker winding down, while only the newest queued request starts next.
func (a *app) finishBackground(run *backgroundScan) {
	a.scanMu.Lock()
	if a.running == run {
		a.running = nil
	}
	if a.running == nil && a.background != nil && !a.background.started && a.background.ctx.Err() == nil {
		a.startBackgroundLocked(a.background)
	}
	a.scanMu.Unlock()
}

// executeForRender always keeps implicit execution local. The central vector stage receives a single local target,
// so selected remote computers contribute neither semantic hints nor node search calls. Explicit actions retain
// the existing fan-out path in app.execute.
func (a *app) executeForRender(ctx context.Context, st *State, prog SearchProgram, now time.Time) *ExecutionResult {
	a.mu.Lock()
	execute, f := a.executeScan, a.fleet
	a.mu.Unlock()
	if execute != nil {
		return execute(ctx, st, prog, now)
	}
	localTarget := target{Name: localMachineName, Key: hubMachineKey, Online: true, Local: true}
	if f != nil {
		for _, t := range f.targets(ctx) {
			if t.Local {
				localTarget = t
				break
			}
		}
	}
	sem := a.vec.hints(ctx, st, f, prog, now, []target{localTarget})
	local := *st
	local.semHints, local.semActive = sem.hints[""], sem.hints != nil
	runProg := prog
	if m := programMachine(prog); localTarget.AliasID != "" && m != "" && machineMatches(m, localTarget.AliasID, localTarget.AliasName) {
		runProg = retargetMachine(prog, hubMachineKey)
	}
	res := executeProgramWithSnapshot(ctx, &local, runProg, now)
	res.Program = prog
	if localTarget.AliasID != "" {
		for _, h := range res.Hits {
			h.MachineName = localTarget.Name
		}
	}
	return sem.apply(res)
}

// invalidateBackground cancels the visible generation and drops its cache. The physical slot is released by
// finishBackground only when the worker returns; a late result cannot publish or start anything except the newest
// still-visible queued request.
func (a *app) invalidateBackground() {
	a.scanMu.Lock()
	if run := a.background; run != nil {
		run.cancel()
		a.background = nil
		a.backgroundGeneration++
	}
	a.scanMu.Unlock()
}

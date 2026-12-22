package main

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"
)

// Runner is an explicitly supplied executor. Only a confirmed result with a
// nonempty receipt counts as success. The packaged app has no such executor.
type Runner func(ctx context.Context, p Proposal) (string, error)

// Executor coordinates approvals and cancellation. The store owns the deadline.
type Executor struct {
	store    *Store
	runner   Runner
	onUpdate func()

	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	timers map[ProposalID]*time.Timer
	wg     sync.WaitGroup
}

func NewExecutor(store *Store, runner Runner, onUpdate func()) *Executor {
	ctx, cancel := context.WithCancel(context.Background())
	e := &Executor{
		store: store, runner: runner, onUpdate: onUpdate,
		ctx: ctx, cancel: cancel, timers: make(map[ProposalID]*time.Timer),
	}
	// A restarted process can still undo until the original deadline.
	// It must never re-dispatch a previously accepted decision.
	e.mu.Lock()
	for _, p := range store.waitingApprovals() {
		e.scheduleLocked(p, true)
	}
	e.mu.Unlock()
	return e
}

func (e *Executor) Decide(id ProposalID, decision Decision, decisionID DecisionID, note string) (DecideResult, error) {
	e.mu.Lock()
	if err := e.ctx.Err(); err != nil {
		e.mu.Unlock()
		return DecideResult{}, err
	}
	res, err := e.store.ApplyDecision(id, decision, decisionID, note)
	if err == nil && !res.Idempotent && decision == DecisionApprove {
		e.scheduleLocked(res.Proposal, false)
	}
	e.mu.Unlock()
	if err == nil {
		e.notifyUpdate()
	}
	return res, err
}

// Undo removes the timer only after the store accepts the cancellation.
func (e *Executor) Undo(id ProposalID) (Proposal, error) {
	e.mu.Lock()
	p, err := e.store.Undo(id)
	if t := e.timers[id]; err == nil && t != nil {
		t.Stop()
		delete(e.timers, id)
	}
	e.mu.Unlock()
	if err == nil {
		e.notifyUpdate()
	}
	return p, err
}

// Requeue puts a deferred/rejected/failed proposal back into the pending deck.
func (e *Executor) Requeue(id ProposalID) (Proposal, error) {
	p, err := e.store.Requeue(id)
	if err != nil {
		return Proposal{}, err
	}
	e.notifyUpdate()
	return p, nil
}

func (e *Executor) scheduleLocked(p Proposal, recovered bool) {
	var delay time.Duration
	if p.UndoUntil != nil {
		delay = p.UndoUntil.Sub(e.store.now())
	}
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		e.mu.Lock()
		if e.timers[p.ID] != timer || e.ctx.Err() != nil {
			e.mu.Unlock()
			return
		}
		delete(e.timers, p.ID)
		if p.UndoUntil != nil && e.store.now().Before(*p.UndoUntil) {
			e.scheduleLocked(p, recovered)
			e.mu.Unlock()
			return
		}
		e.wg.Add(1)
		defer e.wg.Done()

		next, detail := StatusRunning, ""
		switch {
		case recovered:
			next, detail = StatusFailed, interrupted
		case e.runner == nil:
			next, detail = StatusFailed, noExecutor
		}
		claimed, err := e.store.transitionExecution(p, next, "", detail)
		e.mu.Unlock()
		e.afterSave(p, next, "", detail, err)
		if err == nil && claimed.Status == StatusRunning {
			e.run(claimed)
		}
	})
	e.timers[p.ID] = timer
}

func (e *Executor) run(p Proposal) {
	summary, err := e.runner(e.ctx, p)
	next, detail := StatusDone, ""
	switch {
	case err != nil:
		next, detail, summary = StatusFailed, err.Error(), ""
	case e.ctx.Err() != nil:
		next, detail, summary = StatusFailed, interrupted, ""
	}
	_, saveErr := e.store.transitionExecution(p, next, summary, detail)
	e.afterSave(p, next, summary, detail, saveErr)
}

// Keep the existing worker alive only to persist the original outcome. A
// claim that could not be saved is interrupted, never dispatched later.
// Each write rechecks the exact decision and status under the store lock.
func (e *Executor) afterSave(p Proposal, next ProposalStatus, summary, detail string, err error) {
	e.notifyUpdate()
	if !errors.Is(err, errExecutionSave) {
		return
	}
	if next == StatusRunning {
		next, detail = StatusFailed, interrupted
	}
	log.Print("Quick Pick will retry saving a decision")
	for delay := 100 * time.Millisecond; errors.Is(err, errExecutionSave); delay = min(2*delay, 30*time.Second) {
		select {
		case <-e.ctx.Done():
			return
		case <-time.After(delay):
		}
		_, err = e.store.transitionExecution(p, next, summary, detail)
	}
	if err == nil {
		e.notifyUpdate()
	}
}

func (e *Executor) notifyUpdate() {
	if e.onUpdate != nil {
		e.onUpdate()
	}
}

// Close stops all pending undo timers and waits for running dispatches to finish.
func (e *Executor) Close() {
	e.mu.Lock()
	e.cancel()
	for id, t := range e.timers {
		t.Stop()
		delete(e.timers, id)
	}
	e.mu.Unlock()
	e.wg.Wait()
}

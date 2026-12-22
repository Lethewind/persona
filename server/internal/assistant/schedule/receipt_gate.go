package schedule

import (
	"context"
	"time"
)

// ReceiptGate routes every receipt-recheck store write through writeGate (roundbind.Judging.Write): once stopped for
// good nothing is written, and writes begun before the stop are counted for shutdown drain.
type ReceiptGate struct {
	c    *Component
	gate func(context.Context, func(context.Context) error) error
}

// GatedReceipts returns a ReceiptGate that sends receipt-recheck writes through gate.
func (c *Component) GatedReceipts(gate func(context.Context, func(context.Context) error) error) ReceiptGate {
	return ReceiptGate{c: c, gate: gate}
}

func (g ReceiptGate) Persist(ctx context.Context, w DelayedWait) (selected DelayedWait, arm bool, err error) {
	err = g.gate(ctx, func(ctx context.Context) error {
		var werr error
		selected, arm, werr = g.c.PersistReceiptRecheck(ctx, w)
		return werr
	})
	return selected, arm, err
}

func (g ReceiptGate) Claim(ctx context.Context, id, token string, now time.Time) (claimed DelayedWait, ok bool, err error) {
	err = g.gate(ctx, func(ctx context.Context) error {
		var cerr error
		claimed, ok, cerr = g.c.ClaimDelayedWait(ctx, id, token, now)
		return cerr
	})
	return claimed, ok, err
}

func (g ReceiptGate) Reschedule(ctx context.Context, w DelayedWait, nextAt time.Time, allowInsert bool) (rescheduled bool, err error) {
	err = g.gate(ctx, func(ctx context.Context) error {
		var rerr error
		rescheduled, rerr = g.c.RescheduleDelayedWait(ctx, w, nextAt, allowInsert)
		return rerr
	})
	return rescheduled, err
}

func (g ReceiptGate) Release(ctx context.Context, w DelayedWait, token string, nextAt time.Time) (released bool, err error) {
	err = g.gate(ctx, func(ctx context.Context) error {
		var rerr error
		released, rerr = g.c.ReleaseReceiptRecheck(ctx, w, token, nextAt)
		return rerr
	})
	return released, err
}

func (g ReceiptGate) Complete(ctx context.Context, id, token string) error {
	return g.gate(ctx, func(ctx context.Context) error { return g.c.CompleteDelayedWait(ctx, id, token) })
}

// PersistOrFallback persists w on a detached context bounded by timeout, refusing to arm when stopped or when err
// reports shutdown (isStoppedErr), and falling back to an unpersisted in-memory recheck on transient store errors.
func (g ReceiptGate) PersistOrFallback(
	ctx context.Context,
	w DelayedWait,
	hasStore bool,
	stopped func() bool,
	detach func(context.Context, time.Duration) (context.Context, func()),
	isStoppedErr func(error) bool,
	logf func(string, ...any),
	label string,
) (DelayedWait, bool, bool) {
	if w.Receipt == nil || w.Receipt.TodoID == "" || !hasStore {
		return w, false, !stopped()
	}
	pctx, cancel := detach(ctx, 5*time.Second)
	defer cancel()
	selected, arm, err := g.Persist(pctx, w)
	if isStoppedErr(err) {
		return DelayedWait{}, false, false
	}
	if err != nil {
		logf("%s %s/%s: %v", label, w.Receipt.MachineID, w.Receipt.SessionID, err)
		return w, false, true
	}
	return selected, true, arm
}

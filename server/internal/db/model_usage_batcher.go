package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// ModelUsageBatchWindow is how long the first concurrent model-usage writer waits so calls finishing in the same
// burst share one upsert. Callers that arrive while a flush is running only enqueue their delta and return.
const ModelUsageBatchWindow = time.Second

const (
	modelUsageWriteTimeout = BackgroundWriteTimeout
	modelUsageCloseTimeout = 15 * time.Second
	modelUsageMaxRetries   = 3 // retries after the initial attempt
	// A failed batch larger than this is dropped instead of being put back at the front of the queue. Ordinary
	// usage batches are far smaller; this keeps a stalled database from retaining an unbounded retry backlog.
	modelUsageRequeueMaxRows = 8192
)

// ModelCallWriter is the single-call model-usage store used by the fallback path.
type ModelCallWriter interface {
	AddModelCall(ctx context.Context, at time.Time, c ModelCall) error
}

type batchedModelCallWriter interface {
	AddModelCallBatched(ctx context.Context, at time.Time, c ModelCall) error
}

// AddModelCallBatched uses the database's in-process coalescing when available and otherwise preserves the direct
// single-call write (test stores and older implementations).
func AddModelCallBatched(ctx context.Context, store ModelCallWriter, at time.Time, c ModelCall) error {
	if batcher, ok := store.(batchedModelCallWriter); ok {
		return batcher.AddModelCallBatched(ctx, at, c)
	}
	return store.AddModelCall(ctx, at, c)
}

type modelUsageQueueBatch struct {
	rows  []ModelUsageDelta
	tries int
}

// AddModelCallBatched enqueues one finished call. Exactly one caller runs the flush loop at a time; later callers
// return after enqueueing, and calls arriving during the database write are flushed by the same loop next round.
func (d *DB) AddModelCallBatched(ctx context.Context, at time.Time, c ModelCall) error {
	failures := int64(0)
	if c.Failed {
		failures = 1
	}
	row := ModelUsageDelta{
		At: at, Judge: c.Judge, Purpose: c.Purpose, Route: c.Route, Provider: c.Provider, Model: c.Model,
		Calls: 1, Failures: failures, InputTokens: c.InputTokens, OutputTokens: c.OutputTokens,
		CacheReadInputTokens: c.CacheReadInputTokens, CacheCreationInputTokens: c.CacheCreationInputTokens,
	}
	d.modelUsageMu.Lock()
	if d.modelUsageClosing {
		d.modelUsageMu.Unlock()
		return nil // the pool is closing; usage analytics is best effort
	}
	d.modelUsagePending = append(d.modelUsagePending, modelUsageQueueBatch{rows: []ModelUsageDelta{row}})
	if d.modelUsageFlushing {
		d.modelUsageMu.Unlock()
		return nil
	}
	d.modelUsageFlushing = true
	d.modelUsageClose = make(chan struct{})
	done := make(chan struct{})
	d.modelUsageDone = done
	closeCh := d.modelUsageClose
	d.modelUsageMu.Unlock()

	finish := func() bool {
		d.modelUsageMu.Lock()
		if len(d.modelUsagePending) > 0 && !d.modelUsageClosing {
			// A producer enqueued after the last take; keep the same flusher alive instead of leaving it idle with
			// no one to wake the next caller.
			d.modelUsageMu.Unlock()
			return false
		}
		d.modelUsageFlushing = false
		close(done)
		d.modelUsageMu.Unlock()
		return true
	}
	var firstErr error
	for {
		timer := time.NewTimer(ModelUsageBatchWindow)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			d.flushModelUsageFinal(ctx)
			if finish() {
				return firstErr
			}
			continue
		case <-closeCh:
			timer.Stop()
			d.flushModelUsageFinal(ctx)
			if finish() {
				return firstErr
			}
			continue
		}

		rows, tries := d.takeModelUsagePending()
		if len(rows) > 0 {
			writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), modelUsageWriteTimeout)
			err := d.writeModelUsage(writeCtx, rows)
			cancel()
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if err != nil && tries < modelUsageMaxRetries && len(rows) <= modelUsageRequeueMaxRows && pgconn.SafeToRetry(err) {
				d.requeueModelUsage(rows, tries+1)
			}
		}

		d.modelUsageMu.Lock()
		closing := d.modelUsageClosing
		d.modelUsageMu.Unlock()
		if closing || ctx.Err() != nil {
			d.flushModelUsageFinal(ctx)
		}
		if finish() {
			return firstErr
		}
	}
}

func (d *DB) writeModelUsage(ctx context.Context, rows []ModelUsageDelta) error {
	if fn := d.modelUsageWriteFn; fn != nil {
		return fn(ctx, rows)
	}
	return d.AddModelUsage(ctx, rows)
}

func (d *DB) takeModelUsagePending() ([]ModelUsageDelta, int) {
	d.modelUsageMu.Lock()
	defer d.modelUsageMu.Unlock()
	var rows []ModelUsageDelta
	tries := 0
	for _, batch := range d.modelUsagePending {
		rows = append(rows, batch.rows...)
		tries = max(tries, batch.tries)
	}
	d.modelUsagePending = nil
	return rows, tries
}

func (d *DB) requeueModelUsage(rows []ModelUsageDelta, tries int) {
	d.modelUsageMu.Lock()
	d.modelUsagePending = append([]modelUsageQueueBatch{{rows: rows, tries: tries}}, d.modelUsagePending...)
	d.modelUsageMu.Unlock()
}

// flushModelUsageFinal makes one bounded best-effort write for rows still queued at shutdown or cancellation.
func (d *DB) flushModelUsageFinal(parent context.Context) {
	rows, _ := d.takeModelUsagePending()
	if len(rows) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), modelUsageCloseTimeout)
	defer cancel()
	_ = d.writeModelUsage(ctx, rows)
}

// closeModelUsage asks an active flusher to drain and wait briefly for it before the pools close. A queue left by
// an earlier canceled caller is flushed synchronously here.
func (d *DB) closeModelUsage(ctx context.Context) {
	d.modelUsageMu.Lock()
	if d.modelUsageClose == nil {
		d.modelUsageClose = make(chan struct{})
	}
	if !d.modelUsageClosing {
		d.modelUsageClosing = true
		close(d.modelUsageClose)
	}
	done := d.modelUsageDone
	d.modelUsageMu.Unlock()
	if done == nil {
		d.flushModelUsageFinal(context.Background())
		return
	}
	timer := time.NewTimer(modelUsageCloseTimeout)
	defer timer.Stop()
	select {
	case <-done:
		// Close the small window between the flusher's last queue check and done; closing rejects new producers,
		// but a retry/final-write race can still leave a batch behind.
		d.flushModelUsageFinal(context.Background())
	case <-timer.C:
	case <-ctx.Done():
	}
}

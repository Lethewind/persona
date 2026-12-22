package cache

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

type Result[T, P any] struct {
	Value T
	Issue P
}

// Each worker starts a new deadline when it takes a batch. Results keep input
// order, and a failed batch cannot cancel work on its siblings.
func RunBatches[I, T, P any](ctx context.Context, items []I, size, concurrency int, timeout time.Duration, interrupted func(error) P, fetch func(context.Context, []I) (T, P)) []Result[T, P] {
	batches := slices.Collect(slices.Chunk(items, size))
	results := make([]Result[T, P], len(batches))
	var next atomic.Int32
	var workers sync.WaitGroup
	for range min(concurrency, len(batches)) {
		workers.Go(func() {
			for i := int(next.Add(1) - 1); i < len(batches); i = int(next.Add(1) - 1) {
				if err := ctx.Err(); err != nil {
					results[i].Issue = interrupted(err)
					continue
				}
				batchCtx, cancel := context.WithTimeout(ctx, timeout)
				results[i].Value, results[i].Issue = fetch(batchCtx, batches[i])
				cancel()
			}
		})
	}
	workers.Wait()
	return results
}

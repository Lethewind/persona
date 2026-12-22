package main

import (
	"context"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
)

const (
	steamConcurrency = 4
	storeBatchSize   = 50
	batchTimeout     = 6 * time.Second
)

type batchResult[T any] = cache.Result[T, problem]

func runBatches[I, T any](ctx context.Context, items []I, size int, timeout time.Duration, fetch func(context.Context, []I) (T, problem)) []batchResult[T] {
	return cache.RunBatches(ctx, items, size, steamConcurrency, timeout, sanitizeError, fetch)
}

package main

import (
	"context"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
)

type cacheWork struct {
	cache.Work
	notify func(string) error
	views  atomic.Uint32
	push   cache.Batch
}

func (w *cacheWork) init(parent context.Context, notify func(string) error) {
	if w.Work.Init(parent) {
		w.notify = notify
	}
}

func (w *cacheWork) jobs() *cache.Work {
	if w == nil {
		return nil
	}
	return &w.Work
}

const (
	invalidatePage uint32 = 1 << iota
	invalidateSummary
	invalidateAll
)

func (w *cacheWork) invalidate(views uint32) {
	if w == nil || w.notify == nil {
		return
	}
	w.views.Or(views)
	w.push.Schedule(&w.Work, func(ctx context.Context) {
		pending := w.views.Swap(0)
		if ctx.Err() != nil {
			return
		}
		if pending&invalidateAll != 0 {
			_ = w.notify("")
			return
		}
		if pending&invalidatePage != 0 {
			_ = w.notify(extensionID)
		}
		if pending&invalidateSummary != 0 {
			_ = w.notify(summaryID)
		}
	})
}

// push_grading_effective_cache.go is the hub-root seam for the per-manager push
// grading effective-config cache. The pure manager-matching resolution lives in
// internal/hub/push/rules and the concurrent TTL cache engine (single-flight load,
// generation invalidation, cancellation, expiry and last-good-snapshot reuse) lives
// in internal/hub/push/app. The root keeps the Store-backed read adapter and the
// historical lowercase facade names the Pusher and hub assembly tests use.
package hub

import (
	"context"
	"time"

	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
)

// pushGradingEffectiveCache is the root facade over push/app.Cache. The clock is
// injected at construction so the Pusher clock reaches the engine without a
// per-entry synchronization step.
type pushGradingEffectiveCache struct {
	cache *pushapp.Cache
}

func newPushGradingEffectiveCache(ttl time.Duration, now func() time.Time) *pushGradingEffectiveCache {
	if ttl <= 0 {
		ttl = gradingConfigTTL
	}
	return &pushGradingEffectiveCache{cache: pushapp.NewWithClock(ttl, now)}
}

func (c *pushGradingEffectiveCache) loadSnapshot(ctx context.Context, store Store) (pushGradingSnapshot, error) {
	return c.cache.Load(ctx, func(readCtx context.Context) (pushGradingSnapshot, error) {
		return readPushGradingSnapshot(readCtx, store)
	})
}

func (c *pushGradingEffectiveCache) effective(ctx context.Context, store Store, manager string) (pushGradingEffective, error) {
	return c.cache.Effective(ctx, func(readCtx context.Context) (pushGradingSnapshot, error) {
		return readPushGradingSnapshot(readCtx, store)
	}, manager)
}

func (c *pushGradingEffectiveCache) invalidate() {
	c.cache.Invalidate()
}

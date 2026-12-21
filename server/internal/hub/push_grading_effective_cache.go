// push_grading_effective_cache.go is the hub-root seam for the per-manager push
// grading effective-config cache. The pure manager-matching resolution lives in
// internal/hub/push/rules and the concurrent TTL cache engine (single-flight load,
// generation invalidation, cancellation, expiry and last-good-snapshot reuse) lives
// in internal/hub/push/app. The root keeps the Store-backed read adapter and the
// historical lowercase facade names the Pusher and the hub white-box tests use.
package hub

import (
	"context"
	"time"

	pushapp "github.com/nwverse/persona/server/internal/hub/push/app"
)

// pushGradingEffectiveCache is the root facade over push/app.Cache. The clock is
// still held here so the Pusher's injectable now and the historical white-box
// `cache.now = ...` test seam keep working; it is propagated to the engine on
// every entry.
type pushGradingEffectiveCache struct {
	cache *pushapp.Cache
	now   func() time.Time
}

func newPushGradingEffectiveCache(ttl time.Duration) *pushGradingEffectiveCache {
	if ttl <= 0 {
		ttl = gradingConfigTTL
	}
	return &pushGradingEffectiveCache{cache: pushapp.New(ttl)}
}

// syncClock hands the root-injected clock to the engine. The engine reads it under
// its own mutex while evaluating expiry and stamping a fresh TTL.
func (c *pushGradingEffectiveCache) syncClock() {
	if c.now != nil {
		c.cache.SetClock(c.now)
	}
}

func (c *pushGradingEffectiveCache) loadSnapshot(ctx context.Context, store Store) (pushGradingSnapshot, error) {
	c.syncClock()
	return c.cache.Load(ctx, func(readCtx context.Context) (pushGradingSnapshot, error) {
		return readPushGradingSnapshot(readCtx, store)
	})
}

func (c *pushGradingEffectiveCache) effective(ctx context.Context, store Store, manager string) (pushGradingEffective, error) {
	c.syncClock()
	return c.cache.Effective(ctx, func(readCtx context.Context) (pushGradingSnapshot, error) {
		return readPushGradingSnapshot(readCtx, store)
	}, manager)
}

func (c *pushGradingEffectiveCache) invalidate() {
	c.cache.Invalidate()
}

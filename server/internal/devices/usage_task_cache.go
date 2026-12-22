package devices

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/nwverse/persona/server/internal/devicewire"
)

const (
	usageTaskCacheTTL        = 30 * time.Second
	usageTaskCacheMaxEntries = 64
	usageTaskLoadTimeout     = 30 * time.Second
)

type usageTaskCacheEntry struct {
	value     any
	expiresAt time.Time
}

// usageTaskCache provides a bounded, short-TTL in-memory cache with
// singleflight coalescing for the read-only task-outcome endpoints.
// Zero value is ready to use. Callers MUST check usageTaskOutcomesEnabled(ctx)
// before consulting this cache so turning the switch off immediately returns
// 404 even while entries are warm.
type usageTaskCache struct {
	mu      sync.Mutex
	entries map[string]usageTaskCacheEntry
	sf      singleflight.Group
	nowFn   func() time.Time // nil uses time.Now
}

func (c *usageTaskCache) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *usageTaskCache) get(key string) (any, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		return nil, false
	}
	e, ok := c.entries[key]
	if !ok {
		return nil, false
	}
	if !now.Before(e.expiresAt) {
		delete(c.entries, key)
		return nil, false
	}
	return e.value, true
}

func (c *usageTaskCache) put(key string, val any) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = make(map[string]usageTaskCacheEntry)
	}
	// Evict expired entries before enforcing the size cap.
	for k, e := range c.entries {
		if !now.Before(e.expiresAt) {
			delete(c.entries, k)
		}
	}
	if _, exists := c.entries[key]; !exists && len(c.entries) >= usageTaskCacheMaxEntries {
		var oldestKey string
		var oldestExp time.Time
		first := true
		for k, e := range c.entries {
			if first || e.expiresAt.Before(oldestExp) {
				oldestKey = k
				oldestExp = e.expiresAt
				first = false
			}
		}
		if oldestKey != "" {
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = usageTaskCacheEntry{
		value:     val,
		expiresAt: now.Add(usageTaskCacheTTL),
	}
}

func (c *usageTaskCache) getOrLoad(ctx context.Context, key string, load func(context.Context) (any, error)) (any, error) {
	if v, ok := c.get(key); ok {
		return v, nil
	}
	ch := c.sf.DoChan(key, func() (any, error) {
		if v, ok := c.get(key); ok {
			return v, nil
		}
		// Decouple the shared singleflight load from any single waiter's
		// cancellation while keeping an upper time bound.
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), usageTaskLoadTimeout)
		defer cancel()
		v, err := load(loadCtx)
		if err != nil {
			return nil, err
		}
		c.put(key, v)
		return v, nil
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val, nil
	}
}

func usageTaskCacheKey(kind string, q usageTaskQuery, from, to time.Time, loc *time.Location, todoID string) string {
	zone := "UTC"
	if loc != nil {
		zone = loc.String()
	}
	var b strings.Builder
	b.Grow(96)
	b.WriteString(kind)
	b.WriteByte(0)
	b.WriteString(strconv.Itoa(q.Days))
	b.WriteByte(0)
	b.WriteString(strconv.FormatInt(from.Unix(), 10))
	b.WriteByte(0)
	b.WriteString(strconv.FormatInt(to.Unix(), 10))
	b.WriteByte(0)
	b.WriteString(zone)
	b.WriteByte(0)
	writeSortedCSV(&b, q.Machines)
	b.WriteByte(0)
	writeSortedCSV(&b, q.Models)
	b.WriteByte(0)
	writeSortedCSV(&b, q.Agents)
	b.WriteByte(0)
	b.WriteString(q.ProjectKey)
	b.WriteByte(0)
	b.WriteString(q.TaskID)
	b.WriteByte(0)
	b.WriteString(todoID)
	return b.String()
}

func writeSortedCSV(b *strings.Builder, items []string) {
	if len(items) == 0 {
		return
	}
	if len(items) == 1 {
		b.WriteString(items[0])
		return
	}
	cp := slices.Clone(items)
	slices.Sort(cp)
	for i, s := range cp {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s)
	}
}

func (d *Devices) cachedTaskOutcomes(ctx context.Context, q usageTaskQuery, from, to time.Time, loc *time.Location) (devicewire.UsageTaskOutcomes, error) {
	key := usageTaskCacheKey("outcomes", q, from, to, loc, "")
	v, err := d.usageTaskCache.getOrLoad(ctx, key, func(lctx context.Context) (any, error) {
		return d.buildTaskOutcomes(lctx, q, from, to, loc)
	})
	if err != nil {
		return devicewire.UsageTaskOutcomes{}, err
	}
	return v.(devicewire.UsageTaskOutcomes), nil
}

func (d *Devices) cachedCoverageGaps(ctx context.Context, q usageTaskQuery, from, to time.Time, loc *time.Location) (devicewire.UsageCoverageGaps, error) {
	key := usageTaskCacheKey("coverage", q, from, to, loc, "")
	v, err := d.usageTaskCache.getOrLoad(ctx, key, func(lctx context.Context) (any, error) {
		return d.buildCoverageGaps(lctx, q, from, to, loc)
	})
	if err != nil {
		return devicewire.UsageCoverageGaps{}, err
	}
	return v.(devicewire.UsageCoverageGaps), nil
}

func (d *Devices) cachedTaskDetail(ctx context.Context, todoID string, q usageTaskQuery, from, to time.Time, loc *time.Location) (devicewire.UsageTaskDetail, error) {
	key := usageTaskCacheKey("detail", q, from, to, loc, todoID)
	v, err := d.usageTaskCache.getOrLoad(ctx, key, func(lctx context.Context) (any, error) {
		return d.buildTaskDetail(lctx, todoID, q, from, to)
	})
	if err != nil {
		return devicewire.UsageTaskDetail{}, err
	}
	return v.(devicewire.UsageTaskDetail), nil
}

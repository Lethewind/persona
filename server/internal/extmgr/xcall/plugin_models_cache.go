package xcall

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// PluginRuntimeToken fences cached plugin model choices to one hosted extension instance and process generation.
type PluginRuntimeToken struct {
	ext any
	gen uint64
}

// NewPluginRuntimeToken constructs a comparable fencing token for one hosted extension instance and process generation.
func NewPluginRuntimeToken(ext any, gen uint64) PluginRuntimeToken {
	return PluginRuntimeToken{ext: ext, gen: gen}
}

const (
	PluginModelsTTL          = 30 * time.Second
	PluginModelsErrTTL       = 5 * time.Second
	PluginModelsFetchTimeout = 5 * time.Second
)

// PluginModelCache caches extension model choices with per-extension singleflight,
// runtime-instance fencing, short positive/negative TTLs, and explicit lifecycle invalidation.
type PluginModelCache struct {
	mu       sync.Mutex
	now      func() time.Time
	entries  map[string]pluginModelCacheEntry
	inflight map[string]*pluginModelFlight
	gen      uint64
}

type pluginModelCacheEntry struct {
	token     any
	res       assistantwire.VoiceModels
	err       error
	expiresAt time.Time
}

type pluginModelFlight struct {
	done  chan struct{}
	token any
	gen   uint64
	res   assistantwire.VoiceModels
	err   error
}

func (c *PluginModelCache) currentTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func clonePluginModels(m assistantwire.VoiceModels) assistantwire.VoiceModels {
	m.Models = slices.Clone(m.Models)
	return m
}

// Invalidate drops cached and in-flight model choices for ids (no ids or any empty id clears all entries)
// and advances the cache generation so racing in-flight fetches cannot repopulate stale data.
func (c *PluginModelCache) Invalidate(ids ...string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	if len(ids) == 0 {
		clear(c.entries)
		clear(c.inflight)
		return
	}
	for _, id := range ids {
		if id == "" {
			clear(c.entries)
			clear(c.inflight)
			return
		}
		extID := strings.TrimPrefix(id, "plugin.")
		delete(c.entries, extID)
		delete(c.inflight, extID)
	}
}

// ChainOnUp returns an OnUp hook that runs prev (if non-nil) and then invalidates extID.
func (c *PluginModelCache) ChainOnUp(prev func(), extID string) func() {
	return func() {
		if prev != nil {
			prev()
		}
		c.Invalidate(extID)
	}
}

// Get returns cached model choices for extID fenced by runtimeToken, or coalesces a single
// HTTP fetch against client across concurrent callers.
func (c *PluginModelCache) Get(ctx context.Context, extID string, runtimeToken any, client *http.Client) (assistantwire.VoiceModels, error) {
	var zero assistantwire.VoiceModels
	c.mu.Lock()
	now := c.currentTime()
	if entry, ok := c.entries[extID]; ok && entry.token == runtimeToken && now.Before(entry.expiresAt) {
		c.mu.Unlock()
		return clonePluginModels(entry.res), entry.err
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return zero, i18n.Err("hub-model_extensions.unreadable")
	}
	if fl, ok := c.inflight[extID]; ok && fl.token == runtimeToken {
		c.mu.Unlock()
		select {
		case <-fl.done:
			return clonePluginModels(fl.res), fl.err
		case <-ctx.Done():
			return zero, i18n.Err("hub-model_extensions.unreadable")
		}
	}
	if c.inflight == nil {
		c.inflight = make(map[string]*pluginModelFlight)
	}
	fl := &pluginModelFlight{done: make(chan struct{}), token: runtimeToken, gen: c.gen}
	c.inflight[extID] = fl
	c.mu.Unlock()

	go func() {
		fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), PluginModelsFetchTimeout)
		defer cancel()
		res, err := fetchPluginModels(fetchCtx, client)

		c.mu.Lock()
		current := c.inflight[extID] == fl
		if current {
			delete(c.inflight, extID)
		}
		fl.res, fl.err = res, err
		if current && c.gen == fl.gen {
			if c.entries == nil {
				c.entries = make(map[string]pluginModelCacheEntry)
			}
			ttl := PluginModelsTTL
			if err != nil {
				ttl = PluginModelsErrTTL
			}
			c.entries[extID] = pluginModelCacheEntry{
				token:     runtimeToken,
				res:       clonePluginModels(res),
				err:       err,
				expiresAt: c.currentTime().Add(ttl),
			}
		}
		c.mu.Unlock()
		close(fl.done)
	}()

	select {
	case <-fl.done:
		return clonePluginModels(fl.res), fl.err
	case <-ctx.Done():
		return zero, i18n.Err("hub-model_extensions.unreadable")
	}
}

func fetchPluginModels(ctx context.Context, client *http.Client) (assistantwire.VoiceModels, error) {
	var result assistantwire.VoiceModels
	req, err := http.NewRequestWithContext(ctx, "GET", "http://plugin/models", nil)
	if err != nil {
		return result, err
	}
	response, err := client.Do(req)
	if err != nil {
		return result, i18n.Err("hub-model_extensions.unreadable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return result, i18n.Err("hub-model_extensions.unavailable")
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&result); err != nil {
		return result, i18n.Err("hub-model_extensions.malformed")
	}
	return result, nil
}

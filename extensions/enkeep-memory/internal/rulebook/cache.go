package rulebook

import (
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
)

// DefaultCacheTTL is how long in-memory rulebook reads are reused when no change event arrives.
const DefaultCacheTTL = 30 * time.Second

// CacheStats exposes observability counters for unit tests and diagnostics.
type CacheStats struct {
	Hits          int64
	Misses        int64
	Invalidations int64
	EntryKeys     int
	HasRulebooks  bool
}

// ActiveRuleSnapshot is a read-only in-memory projection of one active Hub managed rulebook entry
// exported from Cache for pre-compilation standing deduplication.
// It never creates a second local copy on disk and immediately reflects Cache invalidations.
type ActiveRuleSnapshot struct {
	ID          string
	Rulebook    string
	Key         string
	Group       string
	Text        string
	CompactText string
	ExtID       string
	Tags        []string
}

type cachedEntryList struct {
	at      time.Time
	entries []hubapi.LedgerEntry
}

// Cache is a pure in-memory short-lived read cache for Hub rulebook metadata and entries.
// It never persists files to disk and invalidates immediately on event.assistant.entries.changed
// or after any local rulebook write/withdraw.
type Cache struct {
	mu            sync.RWMutex
	ttl           time.Duration
	now           func() time.Time
	rulebooks     []Config
	rulebooksAt   time.Time
	hasRulebooks  bool
	entries       map[string]cachedEntryList
	version       uint64
	hits          int64
	misses        int64
	invalidations int64
}

// NewCache creates a short-lived in-memory Cache. A non-positive ttl defaults to DefaultCacheTTL.
func NewCache(ttl time.Duration) *Cache {
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}
	return &Cache{
		ttl:     ttl,
		now:     time.Now,
		entries: map[string]cachedEntryList{},
	}
}

func (c *Cache) clock() time.Time {
	if c != nil && c.now != nil {
		return c.now()
	}
	return time.Now()
}

func entryCacheKey(rulebook, status string) string {
	return strings.TrimSpace(rulebook) + "\x00" + strings.TrimSpace(status)
}

// GetRulebooks returns cached rulebook configurations if fresh.
func (c *Cache) GetRulebooks() ([]Config, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.hasRulebooks || c.clock().Sub(c.rulebooksAt) >= c.ttl {
		c.misses++
		return nil, false
	}
	c.hits++
	return cloneConfigs(c.rulebooks), true
}

// SetRulebooks stores a fresh copy of the rulebook configuration list in memory.
func (c *Cache) SetRulebooks(configs []Config) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rulebooks = cloneConfigs(configs)
	c.rulebooksAt = c.clock()
	c.hasRulebooks = true
}

// GetEntries returns a defensive clone of cached ledger entries for (rulebook, status) if fresh.
func (c *Cache) GetEntries(rulebook, status string) ([]hubapi.LedgerEntry, bool) {
	if c == nil {
		return nil, false
	}
	key := entryCacheKey(rulebook, status)
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.entries[key]
	if !ok || c.clock().Sub(item.at) >= c.ttl {
		c.misses++
		return nil, false
	}
	c.hits++
	return cloneEntries(item.entries), true
}

// SetEntries caches a defensive copy of entries for (rulebook, status).
func (c *Cache) SetEntries(rulebook, status string, entries []hubapi.LedgerEntry) {
	if c == nil {
		return
	}
	key := entryCacheKey(rulebook, status)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]cachedEntryList{}
	}
	c.entries[key] = cachedEntryList{
		at:      c.clock(),
		entries: cloneEntries(entries),
	}
	c.version++
}

// Invalidate drops cached entries for rulebook immediately; an empty rulebook clears all cached entries and configs.
func (c *Cache) Invalidate(rulebook string) {
	if c == nil {
		return
	}
	rulebook = strings.TrimSpace(rulebook)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invalidations++
	c.version++
	if rulebook == "" {
		c.rulebooks = nil
		c.rulebooksAt = time.Time{}
		c.hasRulebooks = false
		clear(c.entries)
		return
	}
	prefix := rulebook + "\x00"
	for k := range c.entries {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		}
	}
}

// InvalidateAll clears all cached rulebook metadata and entries immediately.
func (c *Cache) InvalidateAll() {
	c.Invalidate("")
}

// Version returns a monotonic counter bumped on every entry cache write or invalidation so downstream
// read caches can cheaply detect changes without copying rule slices.
func (c *Cache) Version() uint64 {
	if c == nil {
		return 0
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.version
}

// ActiveSnapshot returns a deterministic, read-only snapshot of all active managed rulebook entries currently
// held in memory across all cached rulebooks (zero network I/O, zero disk files). For each rulebook slug it
// picks the most recently cached active/all list, excludes superseded, wrong, expired, and probe entries,
// and sorts deterministically by (Rulebook, Key, ID).
func (c *Cache) ActiveSnapshot() ([]ActiveRuleSnapshot, uint64) {
	if c == nil {
		return nil, 0
	}
	c.mu.RLock()
	ver := c.version
	now := c.clock()
	type bestList struct {
		at      time.Time
		status  string
		entries []hubapi.LedgerEntry
	}
	bySlug := map[string]bestList{}
	for k, item := range c.entries {
		slug, status, ok := strings.Cut(k, "\x00")
		if !ok || slug == "" {
			continue
		}
		if status != "active" && status != "all" {
			continue
		}
		prev, exists := bySlug[slug]
		if !exists || item.at.After(prev.at) || (item.at.Equal(prev.at) && status == "active" && prev.status != "active") {
			bySlug[slug] = bestList{at: item.at, status: status, entries: item.entries}
		}
	}
	if len(bySlug) == 0 {
		c.mu.RUnlock()
		return nil, ver
	}
	// Copy active projections while holding RLock so callers receive fully isolated slices.
	var out []ActiveRuleSnapshot
	seenID := map[string]bool{}
	for slug, bl := range bySlug {
		superseded := map[string]bool{}
		for _, e := range bl.entries {
			if e.Supersedes != "" && e.Status != "wrong" {
				superseded[strings.TrimSpace(e.Supersedes)] = true
			}
		}
		for _, e := range bl.entries {
			if e.Type != "rule" || e.Probe() || !IsActiveAt(e, now) {
				continue
			}
			id := strings.TrimSpace(e.ID)
			if id != "" && (superseded[id] || seenID[id]) {
				continue
			}
			rb := e.RulebookSlug()
			if rb == "" {
				rb = slug
			}
			compact := ""
			if e.Rule != nil {
				compact = strings.TrimSpace(e.Rule.CompactText)
			}
			text := strings.TrimSpace(e.Text)
			if text == "" && compact == "" {
				continue
			}
			if id != "" {
				seenID[id] = true
			}
			out = append(out, ActiveRuleSnapshot{
				ID:          id,
				Rulebook:    rb,
				Key:         EffectiveKey(e),
				Group:       EffectiveGroup(e),
				Text:        text,
				CompactText: compact,
				ExtID:       strings.TrimSpace(e.ExtID),
				Tags:        slices.Clone(e.Tags),
			})
		}
	}
	c.mu.RUnlock()

	sort.Slice(out, func(i, j int) bool {
		if out[i].Rulebook != out[j].Rulebook {
			return out[i].Rulebook < out[j].Rulebook
		}
		if out[i].Key != out[j].Key {
			return out[i].Key < out[j].Key
		}
		return out[i].ID < out[j].ID
	})
	return out, ver
}

// Stats returns a snapshot of cache counters.
func (c *Cache) Stats() CacheStats {
	if c == nil {
		return CacheStats{}
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return CacheStats{
		Hits:          c.hits,
		Misses:        c.misses,
		Invalidations: c.invalidations,
		EntryKeys:     len(c.entries),
		HasRulebooks:  c.hasRulebooks,
	}
}

func cloneConfigs(in []Config) []Config {
	if in == nil {
		return nil
	}
	out := make([]Config, len(in))
	for i, cfg := range in {
		cfg.Groups = slices.Clone(cfg.Groups)
		cfg.Scope.Machine = slices.Clone(cfg.Scope.Machine)
		cfg.Scope.Project = slices.Clone(cfg.Scope.Project)
		cfg.Audience.Roles = slices.Clone(cfg.Audience.Roles)
		cfg.Writers.Roles = slices.Clone(cfg.Writers.Roles)
		out[i] = cfg
	}
	return out
}

func cloneEntries(in []hubapi.LedgerEntry) []hubapi.LedgerEntry {
	if in == nil {
		return nil
	}
	out := make([]hubapi.LedgerEntry, len(in))
	for i, e := range in {
		out[i] = cloneEntry(e)
	}
	return out
}

func cloneEntry(e hubapi.LedgerEntry) hubapi.LedgerEntry {
	e.RelayedVia = slices.Clone(e.RelayedVia)
	e.Tags = slices.Clone(e.Tags)
	e.Category = slices.Clone(e.Category)
	e.Scope.Machine = slices.Clone(e.Scope.Machine)
	e.Scope.Project = slices.Clone(e.Scope.Project)
	if e.ExpiresAt != nil {
		t := *e.ExpiresAt
		e.ExpiresAt = &t
	}
	if e.Rule != nil {
		r := *e.Rule
		e.Rule = &r
	}
	if e.Decision != nil {
		d := *e.Decision
		d.Options = slices.Clone(d.Options)
		d.Selected = slices.Clone(d.Selected)
		d.Rejected = slices.Clone(d.Rejected)
		d.Reversible = slices.Clone(d.Reversible)
		e.Decision = &d
	}
	return e
}

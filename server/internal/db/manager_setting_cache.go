package db

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db/settingmap"
	"golang.org/x/sync/singleflight"
)

const (
	managerSettingTimeout       = 5 * time.Second
	managerSettingCapacity      = 256
	managerSettingMaxBytes      = 2 << 20  // 2 MiB per setting or split map
	managerSettingTotalMaxBytes = 16 << 20 // 16 MiB total retained across all cached manager settings
	managerStageMemberCapacity  = 4096
)

// managerSettingCache is a write-invalidated, (revision, xmin)-validated cache for manager
// settings and setting_map_entries. Every read validates against Postgres in a single round-trip
// whose CASE expression skips setting_map_entries aggregation and JSONB detoasting when the row's
// (revision, xmin) is unchanged, preserving cross-writer linearizability across processes and raw SQL.
type managerSettingCache struct {
	mu         sync.Mutex
	entries    map[string]*managerSettingEntry
	totalBytes int
	clock      uint64
	writeGen   atomic.Uint64

	stageMu      sync.Mutex
	stageRev     int64
	stageXmin    string
	stageMembers map[string][]byte // nil value caches member absence at (stageRev, stageXmin)

	hits          atomic.Int64
	misses        atomic.Int64
	invalidations atomic.Int64
}

type managerSettingEntry struct {
	flight   singleflight.Group
	revision int64
	xmin     string
	raw      []byte
	used     uint64
	valid    bool
}

// managerSettingFlightRole groups cold reads by the pool bulkhead they borrow from.
// PoolPrimary is the manager's primary pool, which serves foreground requests, so a
// background-pool read never blocks a foreground cold read of the same key.
func managerSettingFlightRole(ctx context.Context) PoolRole {
	if r := PoolRoleFromContext(ctx); r != PoolPrimary {
		return r
	}
	return PoolForeground
}

type managerSettingResult struct {
	raw      []byte
	revision int64
	xmin     string
	found    bool
}

type managerSettingPeek struct {
	revision int64
	xmin     string
	raw      []byte
	ok       bool
}

type managerSettingLoadFunc func(ctx context.Context, key string, knownRev int64, knownXmin string) (raw []byte, rev int64, xmin string, found bool, err error)

func (c *managerSettingCache) invalidate(keys ...string) {
	c.writeGen.Add(1)
	c.invalidations.Add(1)

	c.mu.Lock()
	if len(keys) == 0 {
		clear(c.entries)
		c.totalBytes = 0
	} else {
		for _, key := range keys {
			if old, ok := c.entries[key]; ok {
				c.totalBytes -= len(old.raw)
				delete(c.entries, key)
			}
		}
	}
	c.mu.Unlock()

	clearStages := len(keys) == 0
	if !clearStages {
		for _, key := range keys {
			if key == TodoStagesKey {
				clearStages = true
				break
			}
		}
	}
	if clearStages {
		c.stageMu.Lock()
		c.stageRev = 0
		c.stageXmin = ""
		clear(c.stageMembers)
		c.stageMu.Unlock()
	}
}

func (c *managerSettingCache) peek(key string) managerSettingPeek {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.entries[key]
	if entry == nil || !entry.valid || entry.revision <= 0 || entry.xmin == "" {
		return managerSettingPeek{}
	}
	c.clock++
	entry.used = c.clock
	return managerSettingPeek{
		revision: entry.revision,
		xmin:     entry.xmin,
		raw:      entry.raw,
		ok:       true,
	}
}

func (c *managerSettingCache) storeIfFresh(genBefore uint64, key string, rev int64, xmin string, raw []byte) {
	if rev <= 0 || xmin == "" || raw == nil || len(raw) > managerSettingMaxBytes {
		return
	}
	if c.writeGen.Load() != genBefore {
		return
	}
	cloned := bytes.Clone(raw)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.writeGen.Load() != genBefore {
		return
	}
	if c.entries == nil {
		c.entries = make(map[string]*managerSettingEntry)
	}
	if old, ok := c.entries[key]; ok {
		c.totalBytes -= len(old.raw)
		delete(c.entries, key)
	}
	c.evictLocked(len(cloned))
	c.clock++
	c.entries[key] = &managerSettingEntry{
		revision: rev,
		xmin:     xmin,
		raw:      cloned,
		used:     c.clock,
		valid:    true,
	}
	c.totalBytes += len(cloned)
}

func (c *managerSettingCache) evictLocked(incoming int) {
	for len(c.entries) >= managerSettingCapacity || (c.totalBytes+incoming > managerSettingTotalMaxBytes && len(c.entries) > 0) {
		var victimKey string
		var victimUsed uint64
		found := false
		for k, e := range c.entries {
			if !e.valid {
				continue // do not evict an in-flight cold read
			}
			if !found || e.used < victimUsed {
				victimKey = k
				victimUsed = e.used
				found = true
			}
		}
		if !found {
			break
		}
		c.totalBytes -= len(c.entries[victimKey].raw)
		delete(c.entries, victimKey)
	}
}

func (c *managerSettingCache) read(ctx context.Context, key string, load managerSettingLoadFunc) ([]byte, int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, false, err
	}
	// Fast path: we have a cached value; validate its (revision, xmin) in one round-trip.
	// When unchanged, Postgres returns NULL for the payload without scanning setting_map_entries
	// or detoasting JSONB. When changed externally, the same query returns the fresh value.
	if cached := c.peek(key); cached.ok {
		genBefore := c.writeGen.Load()
		raw, rev, xmin, found, err := load(ctx, key, cached.revision, cached.xmin)
		if err != nil {
			return nil, 0, false, err
		}
		if !found {
			c.invalidate(key)
			return nil, 0, false, nil
		}
		if raw == nil && rev == cached.revision && xmin == cached.xmin {
			c.hits.Add(1)
			return bytes.Clone(cached.raw), rev, true, nil
		}
		c.misses.Add(1)
		c.storeIfFresh(genBefore, key, rev, xmin, raw)
		return bytes.Clone(raw), rev, true, nil
	}

	// Cold path: coalesce concurrent cold reads of the same key via singleflight.
	c.mu.Lock()
	entry := c.entries[key]
	if entry != nil && entry.valid {
		cached := managerSettingPeek{revision: entry.revision, xmin: entry.xmin, raw: entry.raw, ok: true}
		c.clock++
		entry.used = c.clock
		c.mu.Unlock()
		genBefore := c.writeGen.Load()
		raw, rev, xmin, found, err := load(ctx, key, cached.revision, cached.xmin)
		if err != nil {
			return nil, 0, false, err
		}
		if !found {
			c.invalidate(key)
			return nil, 0, false, nil
		}
		if raw == nil && rev == cached.revision && xmin == cached.xmin {
			c.hits.Add(1)
			return bytes.Clone(cached.raw), rev, true, nil
		}
		c.misses.Add(1)
		c.storeIfFresh(genBefore, key, rev, xmin, raw)
		return bytes.Clone(raw), rev, true, nil
	}
	if entry == nil {
		if c.entries == nil {
			c.entries = make(map[string]*managerSettingEntry)
		}
		entry = &managerSettingEntry{}
		c.entries[key] = entry
	}
	role := managerSettingFlightRole(ctx)
	genBefore := c.writeGen.Load()
	result := entry.flight.DoChan(string(role.name), func() (any, error) {
		queryCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), managerSettingTimeout)
		defer cancel()
		raw, rev, xmin, found, err := load(queryCtx, key, 0, "")
		if err != nil {
			c.mu.Lock()
			// Another role may have published a valid value while this query waited.
			// Only remove the entry when this role's flight is the one still owning it.
			if c.entries[key] == entry && !entry.valid {
				delete(c.entries, key)
			}
			c.mu.Unlock()
			return nil, err
		}
		c.misses.Add(1)
		c.mu.Lock()
		if c.entries[key] == entry && !entry.valid {
			if !found || rev <= 0 || xmin == "" || raw == nil || len(raw) > managerSettingMaxBytes || c.writeGen.Load() != genBefore {
				delete(c.entries, key)
			} else {
				c.evictLocked(len(raw))
				c.clock++
				entry.revision = rev
				entry.xmin = xmin
				entry.raw = bytes.Clone(raw)
				entry.used = c.clock
				entry.valid = true
				c.totalBytes += len(entry.raw)
			}
		}
		c.mu.Unlock()
		return managerSettingResult{raw: raw, revision: rev, xmin: xmin, found: found}, nil
	})
	c.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, 0, false, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return nil, 0, false, r.Err
		}
		res := r.Val.(managerSettingResult)
		if !res.found {
			return nil, 0, false, nil
		}
		return bytes.Clone(res.raw), res.revision, true, nil
	}
}

func (c *managerSettingCache) peekStages(ids []string) (rev int64, xmin string, entries map[string][]byte, allHit bool) {
	c.stageMu.Lock()
	defer c.stageMu.Unlock()
	if c.stageRev <= 0 || c.stageXmin == "" || len(c.stageMembers) == 0 {
		return 0, "", nil, false
	}
	entries = make(map[string][]byte, len(ids))
	for _, id := range ids {
		val, ok := c.stageMembers[id]
		if !ok {
			return 0, "", nil, false
		}
		if val != nil {
			entries[id] = val
		}
	}
	return c.stageRev, c.stageXmin, entries, true
}

func (c *managerSettingCache) storeStagesIfFresh(genBefore uint64, rev int64, xmin string, requested []string, fetched map[string]json.RawMessage) {
	if rev <= 0 || xmin == "" || c.writeGen.Load() != genBefore {
		return
	}
	c.stageMu.Lock()
	defer c.stageMu.Unlock()
	if c.writeGen.Load() != genBefore {
		return
	}
	if c.stageRev != rev || c.stageXmin != xmin || c.stageMembers == nil {
		c.stageRev = rev
		c.stageXmin = xmin
		c.stageMembers = make(map[string][]byte, min(len(requested), managerStageMemberCapacity))
	}
	for _, id := range requested {
		if len(c.stageMembers) >= managerStageMemberCapacity {
			if _, exists := c.stageMembers[id]; !exists {
				break
			}
		}
		if raw, ok := fetched[id]; ok {
			if len(raw) > managerSettingMaxBytes {
				continue
			}
			c.stageMembers[id] = bytes.Clone(raw)
		} else {
			c.stageMembers[id] = nil
		}
	}
}

func (d *DB) loadManagerSetting(ctx context.Context, key string, knownRev int64, knownXmin string) ([]byte, int64, string, bool, error) {
	var rev int64
	var xmin string
	var raw []byte
	q := `SELECT revision, xmin::text,
		CASE WHEN $2::bigint > 0 AND revision = $2 AND xmin::text = $3 THEN NULL
		     ELSE ` + settingmap.Value("settings", key) + ` END
		FROM settings WHERE key = $1`
	err := d.pool.QueryRow(ctx, q, key, knownRev, knownXmin).Scan(&rev, &xmin, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, "", false, nil
	}
	if err != nil {
		return nil, 0, "", false, err
	}
	return raw, rev, xmin, true, nil
}

// loadManagerSettingsBatch reads multiple manager settings in one statement snapshot while
// validating cached entries by (revision, xmin) so unchanged split maps and TOAST values are
// never re-aggregated or retransferred.
func (d *DB) loadManagerSettingsBatch(ctx context.Context, keys []string) (map[string]json.RawMessage, map[string]int64, error) {
	out := make(map[string]json.RawMessage, len(keys))
	revs := make(map[string]int64, len(keys))
	if len(keys) == 0 {
		return out, revs, nil
	}
	unique := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, k := range keys {
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		unique = append(unique, k)
	}

	knownRevs := make([]int64, len(unique))
	knownXmins := make([]string, len(unique))
	cachedRaws := make(map[string][]byte, len(unique))
	genBefore := d.managerSettings.writeGen.Load()
	for i, k := range unique {
		if p := d.managerSettings.peek(k); p.ok {
			knownRevs[i] = p.revision
			knownXmins[i] = p.xmin
			cachedRaws[k] = p.raw
		}
	}

	q := `SELECT settings.key, settings.revision, settings.xmin::text,
		CASE WHEN req.k_rev > 0 AND settings.revision = req.k_rev AND settings.xmin::text = req.k_xmin THEN NULL
		     ELSE ` + settingmap.Value("settings") + ` END
		FROM unnest($1::text[], $2::bigint[], $3::text[]) AS req(k_key, k_rev, k_xmin)
		JOIN settings ON settings.key = req.k_key`
	rows, err := d.pool.Query(ctx, q, unique, knownRevs, knownXmins)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	present := make(map[string]struct{}, len(unique))
	for rows.Next() {
		var key, xmin string
		var rev int64
		var raw []byte
		if err := rows.Scan(&key, &rev, &xmin, &raw); err != nil {
			return nil, nil, err
		}
		present[key] = struct{}{}
		revs[key] = rev
		if raw == nil {
			if cached, ok := cachedRaws[key]; ok {
				d.managerSettings.hits.Add(1)
				out[key] = json.RawMessage(bytes.Clone(cached))
				continue
			}
		}
		d.managerSettings.misses.Add(1)
		d.managerSettings.storeIfFresh(genBefore, key, rev, xmin, raw)
		out[key] = json.RawMessage(bytes.Clone(raw))
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var absent []string
	for _, k := range unique {
		if _, ok := present[k]; !ok {
			if _, wasCached := cachedRaws[k]; wasCached {
				absent = append(absent, k)
			}
		}
	}
	if len(absent) > 0 {
		d.managerSettings.invalidate(absent...)
	}
	return out, revs, nil
}

func (d *DB) loadTodoStagesByIDCached(ctx context.Context, ids []string, out any) error {
	unique := make([]string, 0, len(ids))
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
	}

	genBefore := d.managerSettings.writeGen.Load()
	knownRev, knownXmin, cachedMembers, allHit := d.managerSettings.peekStages(unique)
	if !allHit {
		knownRev = 0
		knownXmin = ""
	}

	q := `SELECT revision, xmin::text,
		CASE WHEN $3::bigint > 0 AND revision = $3 AND xmin::text = $4 THEN NULL
		     ELSE COALESCE(` + settingmap.SelectedEntriesExpr + `, '{}'::jsonb) END
		FROM settings WHERE key = $1`
	var rev int64
	var xmin string
	var raw []byte
	err := d.pool.QueryRow(ctx, q, TodoStagesKey, unique, knownRev, knownXmin).Scan(&rev, &xmin, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		d.managerSettings.invalidate(TodoStagesKey)
		return decodeJSONReset(out, []byte("{}"))
	}
	if err != nil {
		return err
	}
	if raw == nil && allHit && rev == knownRev && xmin == knownXmin {
		d.managerSettings.hits.Add(1)
		encoded, err := encodeRawMemberMap(cachedMembers)
		if err != nil {
			return err
		}
		return decodeJSONReset(out, encoded)
	}
	d.managerSettings.misses.Add(1)
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	var parsed map[string]json.RawMessage
	if json.Unmarshal(raw, &parsed) == nil {
		d.managerSettings.storeStagesIfFresh(genBefore, rev, xmin, unique, parsed)
	}
	return decodeJSONReset(out, raw)
}

func encodeRawMemberMap(members map[string][]byte) ([]byte, error) {
	if len(members) == 0 {
		return []byte("{}"), nil
	}
	size := 2
	for k, v := range members {
		size += len(k) + len(v) + 5
	}
	buf := make([]byte, 0, size)
	buf = append(buf, '{')
	first := true
	for k, v := range members {
		if !first {
			buf = append(buf, ',')
		}
		first = false
		buf = appendJSONString(buf, k)
		buf = append(buf, ':')
		trimmed := bytes.TrimSpace(v)
		if len(trimmed) == 0 {
			buf = append(buf, "null"...)
		} else {
			buf = append(buf, trimmed...)
		}
	}
	buf = append(buf, '}')
	return buf, nil
}

// appendJSONString appends a valid RFC 8259 JSON string literal without reflection.
func appendJSONString(dst []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return append(dst, '"')
}

func decodeJSONReset(out any, raw []byte) error {
	// Match pgx's JSON scan, which resets a reused destination map/struct first.
	if err := json.Unmarshal([]byte("null"), out); err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

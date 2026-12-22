package main

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
	"github.com/nwverse/persona/sdk/go/wire"
)

const storageStatsName = "steam_storage_stats"

var storageStatsTool = wire.ConnectorTool{
	Name:        storageStatsName,
	Description: "Read the Steam extension's local storage usage, including essential data, rebuildable caches and the disk cache limit.",
	InputSchema: json.RawMessage(`{"type":"object"}`),
}

type storagePart struct {
	Bytes int64 `json:"bytes"`
	Files int   `json:"files"`
	Items int   `json:"items"`
}

type storageStats struct {
	Essential       map[string]storagePart `json:"essential"`
	Cache           map[string]storagePart `json:"cache"`
	TotalBytes      int64                  `json:"total_bytes"`
	EssentialBytes  int64                  `json:"essential_bytes"`
	CacheBytes      int64                  `json:"cache_bytes"`
	CacheLimitBytes int64                  `json:"cache_limit_bytes"`
}

func (a *app) storageBreakdown() storageStats {
	disk := a.cache.disk
	stats := storageStats{
		Essential:       make(map[string]storagePart),
		Cache:           cacheBreakdown(disk),
		CacheLimitBytes: disk.Limit,
	}
	for group, names := range map[string][]string{
		"backlog":          {"backlog.json"},
		"wishlist_targets": {"wishlist-targets.json"},
		"inbox":            {"events.json"},
		"history":          {"prices.json", "playtime.json", "playtime-recap.json"},
		"topics":           {topicSnapshotName + ".json"},
		"collections":      {"collections.json"},
		"preferences":      {"preferences.json"},
		"guides":           {"guides-v2.json"},
		"workspace":        {"workspace-refs.json", "workspace-proposals.json"},
	} {
		var part storagePart
		if a.dataDir != "" {
			for _, name := range names {
				path := filepath.Join(a.dataDir, storeDirectory, name)
				info, err := os.Lstat(path)
				if err != nil || !info.Mode().IsRegular() {
					continue
				}
				part.Files++
				part.Bytes += info.Size()
				var snapshot local.Record[json.RawMessage]
				if json.Unmarshal(cache.ReadFile(path, local.MaxSize), &snapshot) == nil {
					part.Items += len(snapshot.Entries)
				}
			}
		}
		stats.Essential[group] = part
		stats.EssentialBytes += part.Bytes
	}
	for _, part := range stats.Cache {
		stats.CacheBytes += part.Bytes
	}
	stats.TotalBytes = stats.EssentialBytes + stats.CacheBytes
	return stats
}

func cacheBreakdown(d *cacheDisk) map[string]storagePart {
	parts := map[string]storagePart{
		imageCacheDir: {}, artworkCacheGroup: {}, accountCacheGroup: {},
		wishlistCacheGroup: {}, gameCacheGroup: {}, publicCacheGroup: {},
		friendsCacheGroup: {},
	}
	d.Visit(func(name, path, group string, size int64) {
		part := parts[group]
		part.Bytes += size
		part.Files++
		if name == artworkFile {
			var index []json.RawMessage
			if json.Unmarshal(cache.ReadFile(path, artworkMaxSize), &index) == nil {
				part.Items += len(index)
			}
		} else {
			part.Items++
		}
		parts[group] = part
	})
	return parts
}

// clearCache is the backend for a cache reset action. Slots detect the new
// disk generation, so an in-flight fetch from before the reset cannot store
// a result into the cleared cache.
func (a *app) clearCache() error {
	if err := a.cache.disk.Clear(); err != nil {
		return err
	}
	a.lastAccount.Store(nil)
	a.memory.genres.ClearMemory()
	a.memory.achievements.ClearMemory()

	a.images.mu.Lock()
	a.images.syncLocked()
	a.images.mu.Unlock()
	a.publicStore.mu.Lock()
	a.publicStore.syncKnownLocked()
	a.publicStore.mu.Unlock()

	a.work.invalidate(invalidateAll)
	return nil
}

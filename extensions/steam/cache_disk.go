package main

import (
	"path/filepath"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
)

const (
	cacheDirName   = "steam-cache-v1"
	cacheMaxSize   = 16 << 20
	keyedFileLimit = 2 << 20
	artworkFile    = "artwork_index.json"
	artworkMaxSize = 5 << 20 // Artwork index with covers and up to six screenshot paths per app.
	imageCacheDir  = "images"
	imageDiskItems = 8192
	gameCacheSize  = 16
	storeCacheSize = 64
)

const (
	accountCacheGroup  = "account_library"
	wishlistCacheGroup = "wishlist_prices"
	gameCacheGroup     = "achievements_news"
	publicCacheGroup   = "public_store"
	friendsCacheGroup  = "friends_radar"
	artworkCacheGroup  = "artwork_index"
)

var cacheKinds = map[string]cache.Kind{
	"vanity.json":           {Group: accountCacheGroup, Files: 1, Size: cacheMaxSize},
	"profile.json":          {Group: accountCacheGroup, Files: 1, Size: cacheMaxSize},
	"library.json":          {Group: accountCacheGroup, Files: 1, Size: cacheMaxSize},
	"recent.json":           {Group: accountCacheGroup, Files: 1, Size: cacheMaxSize},
	"wishlist.json":         {Group: wishlistCacheGroup, Files: 1, Size: cacheMaxSize},
	"wish_ids.json":         {Group: wishlistCacheGroup, Files: 1, Size: cacheMaxSize},
	"friend_list.json":      {Group: friendsCacheGroup, Files: 1, Size: cacheMaxSize},
	"friend_state.json":     {Group: friendsCacheGroup, Files: 1, Size: cacheMaxSize},
	"achievements":          {Group: gameCacheGroup, Files: gameCacheSize, Size: keyedFileLimit},
	"achievement_history":   {Group: gameCacheGroup, Files: gameCacheSize, Size: cacheMaxSize},
	"achievement_rates":     {Group: gameCacheGroup, Files: gameCacheSize, Size: cacheMaxSize},
	"achievement_schema":    {Group: gameCacheGroup, Files: gameCacheSize, Size: cacheMaxSize},
	"news":                  {Group: gameCacheGroup, Files: gameCacheSize, Size: keyedFileLimit},
	"news_names":            {Group: gameCacheGroup, Files: gameCacheSize, Size: keyedFileLimit},
	"store_highlights":      {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_search":          {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_details":         {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_rich_details":    {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_rich_reviews":    {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_regional_prices": {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_tags":            {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_categories":      {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"discovery_search":      {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"discovery_details":     {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_browse":          {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	"store_reviews":         {Group: publicCacheGroup, Files: storeCacheSize, Size: keyedFileLimit},
	artworkFile:             {Group: artworkCacheGroup, Files: 1, Size: artworkMaxSize},
	imageCacheDir:           {Group: imageCacheDir, Files: imageDiskItems, Size: maxImageBytes + 8},
}

type cacheDisk = cache.Disk

func newCacheDisk(dataDir string, limit int64) *cacheDisk {
	if dataDir != "" {
		dataDir = filepath.Join(dataDir, cacheDirName)
	}
	return cache.NewDisk(dataDir, limit, cacheKinds)
}

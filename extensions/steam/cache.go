package main

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/cache"
)

const (
	vanityTTL       = 7 * 24 * time.Hour
	profileTTL      = 8 * time.Hour
	libraryTTL      = 8 * time.Hour
	presenceTTL     = 10 * time.Minute
	recentTTL       = 15 * time.Minute
	wishlistTTL     = 30 * time.Minute
	achievementsTTL = 6 * time.Hour
	maxStaleAge     = 7 * 24 * time.Hour
	retryDelay      = 30 * time.Second
)

type reading[T any] = cache.Reading[T, problem]
type cacheRecord[T any] = cache.Record[T]
type cacheSlot[T any] = cache.Slot[T, problem]
type keyedCache[T any] = cache.Keyed[T, problem]
type viewReadKey = cache.ViewReadKey

type cacheEnv struct {
	disk *cacheDisk
	work *cacheWork
	now  func() time.Time
}

func (env cacheEnv) settings() cache.Env[problem] {
	return cache.Env[problem]{
		Disk: env.disk, Work: env.work.jobs(), Now: env.now,
		MaxStaleAge: maxStaleAge, RetryDelay: retryDelay, RefreshTimeout: readBudget,
		Temporary: problem.temporary, Interrupted: sanitizeError,
		Empty: problemResponse, Canceled: problemCanceled, DiscardAll: problemWishlist,
		OnChange: func() { env.work.invalidate(invalidatePage | invalidateSummary) },
	}
}

func newSlot[T any](env cacheEnv, name string) *cacheSlot[T] {
	return cache.NewSlot[T](env.settings(), name)
}

func newKeyedCache[T any](env cacheEnv, kind string) keyedCache[T] {
	return cache.NewKeyed[T](env.settings(), kind, cacheKinds[kind].Files)
}

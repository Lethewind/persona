package codexhome

import "time"

// ScanCompletion is the pure cache update a completed bounded home scan
// applies (node codexHomeIndex.scan). It is the single rule for what a scan
// result may cache: only a clean successful scan with a positive freshness
// window gets a fresh deadline; a confirmed-absent home increments the miss
// streak (used by AbsentBackoff), a present home resets it; every failed or
// unfresh scan clears freshness and the miss streak so a transient error can
// recover on the next bounded scan. The underlying record is unexported and
// exposed through the alias so the library adds no exported-field record.
type ScanCompletion = scanCompletion

type scanCompletion struct {
	FreshUntil time.Time
	Misses     int
	Cached     bool
}

// ApplyScanResult computes the cache entry transition for one worker result.
func ApplyScanResult(ok, absent bool, freshFor time.Duration, prevMisses int, now time.Time) ScanCompletion {
	if ok && freshFor > 0 {
		misses := 0
		if absent {
			misses = prevMisses + 1
		}
		return ScanCompletion{FreshUntil: now.Add(freshFor), Misses: misses, Cached: true}
	}
	return ScanCompletion{FreshUntil: time.Time{}, Misses: 0, Cached: false}
}

// ScanFresh reports whether a cached entry is still within its freshness
// deadline. A zero deadline is never fresh.
func ScanFresh(freshUntil, now time.Time) bool { return !freshUntil.IsZero() && now.Before(freshUntil) }

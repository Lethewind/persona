package supervisepure

import "time"

// BackgroundBreakerBackoff returns the bounded exponential backoff for trip count trips.
func BackgroundBreakerBackoff(trips int, base, maxDelay time.Duration) time.Duration {
	if trips <= 1 {
		return base
	}
	d := base
	for i := 1; i < trips && d < maxDelay; i++ {
		if d > maxDelay/2 {
			return maxDelay
		}
		d *= 2
	}
	return min(d, maxDelay)
}

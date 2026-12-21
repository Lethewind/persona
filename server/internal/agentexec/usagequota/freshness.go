package usagequota

import "time"

// Fresh reports whether a sample stamped at is still within ttl of now. The
// rule is monotonic-clock safe for wall-clock corrections: age is computed as
// now-at, and a backward step makes age negative, so the entry is treated as
// stale and re-probed instead of being served from a future-dated stamp. The
// upper bound is exclusive exactly at ttl (age == ttl is due for a refresh).
//
// Time is an argument: this library performs no clock read, so callers own the
// clock seam and tests can drive forward and backward steps deterministically.
func Fresh(at, now time.Time, ttl time.Duration) bool {
	age := now.Sub(at)
	return age >= 0 && age < ttl
}

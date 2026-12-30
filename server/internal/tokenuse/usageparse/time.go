package usageparse

import (
	"math"
	"time"
)

var (
	minUnixNanoTime = time.Unix(0, math.MinInt64)
	maxUnixNanoTime = time.Unix(0, math.MaxInt64)
)

// timeNanos carries a parsed wire time into the core model's Unix-nanoseconds field. A zero time or a time outside
// int64 Unix-nanosecond bounds is unrepresentable and becomes 0, the core's one meaning of "no time".
func timeNanos(t time.Time) int64 {
	if t.IsZero() || t.Before(minUnixNanoTime) || t.After(maxUnixNanoTime) {
		return 0
	}
	return t.UnixNano()
}

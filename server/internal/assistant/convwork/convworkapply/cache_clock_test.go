package convworkapply

import (
	"testing"
	"time"
)

func TestCacheClockRollbackMarker(t *testing.T) {
	now := time.Now()
	var cache Cache
	cache.compute(now, 1, nil)
	// A system clock step changes wall time without changing the monotonic reading.
	// Storing a wall-only marker lets validLocked detect that backward step.
	if cache.computedAt != now.Round(0) {
		t.Fatalf("computedAt retained a monotonic reading: %v want %v", cache.computedAt, now.Round(0))
	}
}

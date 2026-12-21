package convswitch

import (
	"errors"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	DefaultMachineFallbackMaxPerWindow = 3
	DefaultMachineFallbackWindow       = 10 * time.Minute
	EnvMachineFallbackRateMode         = "PERSONA_MACHINE_FALLBACK_RATE_MODE"
)

// ErrMachineFallbackRateLimited reports that automatic cross-machine failover hit its sliding-window rate cap.
var ErrMachineFallbackRateLimited = errors.New("automatic machine failover rate limited")

type machineFallbackRateLimiter struct {
	mu       sync.Mutex
	maxCount int
	window   time.Duration
	inflight int
}

func (l *machineFallbackRateLimiter) limits() (int, time.Duration) {
	l.mu.Lock()
	maxCount, window := l.maxCount, l.window
	l.mu.Unlock()
	if maxCount <= 0 {
		maxCount = DefaultMachineFallbackMaxPerWindow
	}
	if window <= 0 {
		window = DefaultMachineFallbackWindow
	}
	return maxCount, window
}

func (l *machineFallbackRateLimiter) tryReserve(recent, limit int) (bool, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if total := recent + l.inflight; total >= limit {
		return false, total
	}
	l.inflight++
	return true, recent + l.inflight
}

func (l *machineFallbackRateLimiter) release() {
	l.mu.Lock()
	if l.inflight > 0 {
		l.inflight--
	}
	l.mu.Unlock()
}

func countRecentMachineFallbacks(state ConversationSwitchState, now time.Time, window time.Duration) int {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff, count := now.Add(-window), 0
	for _, b := range state.Batches {
		if b.MachineFallback != nil && !b.CreatedAt.IsZero() && b.CreatedAt.After(cutoff) {
			count++
		}
	}
	return count
}

func machineFallbackRateObserve() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(EnvMachineFallbackRateMode)), "observe")
}

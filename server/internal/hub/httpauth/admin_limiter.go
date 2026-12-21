package httpauth

import (
	"sync"
	"time"
)

// LoginPolicy is the failure-window policy the administrator sign-in limiter needs. The hub's
// root SecurityConfig satisfies it with its configured thresholds.
type LoginPolicy interface {
	Failures() int
	Window() time.Duration
	Block() time.Duration
	MaxSources() int
}

type loginBucket struct {
	failures int
	until    time.Time
	blocked  bool
}

// LoginLimiter is the per-source failure book for administrator sign-in and setup-code guesses.
// It is the same bounded-eviction algorithm the hub root uses for every auth source; the admin
// component owns its per-source and public-shared instances as the single writer.
type LoginLimiter struct {
	mu         sync.Mutex
	buckets    map[string]loginBucket
	nextSweep  time.Time
	nextLog    time.Time
	suppressed uint64
}

func (l *LoginLimiter) sweep(now time.Time) {
	if now.Before(l.nextSweep) {
		return
	}
	for key, b := range l.buckets {
		if !now.Before(b.until) {
			delete(l.buckets, key)
		}
	}
	l.nextSweep = now.Add(time.Minute)
}

// Retry applies to failed authentication, after credentials have been checked. A table filled
// by someone cycling through many prefixes must not lock every other source out (Fail makes room
// instead), and the credentials are far too long to guess one attempt at a time anyway.
func (l *LoginLimiter) Retry(key string, now time.Time, cfg LoginPolicy) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	if b, ok := l.buckets[key]; ok {
		if !now.Before(b.until) {
			delete(l.buckets, key)
		} else if b.blocked {
			return b.until.Sub(now)
		}
	}
	return 0
}

// Evict makes room for a new source: the unblocked bucket that ends first, else the blocked one
// that ends first.
func (l *LoginLimiter) evict() {
	victim, victimBlocked := "", true
	var until time.Time
	for key, b := range l.buckets {
		better := victim == "" || (victimBlocked && !b.blocked) || (victimBlocked == b.blocked && b.until.Before(until))
		if better {
			victim, victimBlocked, until = key, b.blocked, b.until
		}
	}
	delete(l.buckets, victim)
}

func (l *LoginLimiter) Fail(key string, now time.Time, cfg LoginPolicy) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	if l.buckets == nil {
		l.buckets = map[string]loginBucket{}
	}
	b, exists := l.buckets[key]
	if !exists && len(l.buckets) >= cfg.MaxSources() {
		l.nextSweep = time.Time{}
		l.sweep(now)
		if len(l.buckets) >= cfg.MaxSources() {
			l.evict()
		}
	}
	if !now.Before(b.until) {
		b = loginBucket{until: now.Add(cfg.Window())}
	}
	b.failures++
	if b.failures >= cfg.Failures() && !b.blocked {
		b.blocked, b.until = true, now.Add(cfg.Block())
	}
	l.buckets[key] = b
	return b.failures
}

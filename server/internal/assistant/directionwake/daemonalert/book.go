package daemonalert

import (
	"sync"
	"time"
)

type pairKey struct {
	source string
	target string
}

type dedupeKey struct {
	target string
	source string
	key    string
}

type deliveredAlert struct {
	at       time.Time
	severity string
}

// Book holds the in-memory sliding windows and delivered-key cooldowns for one manager. A manager restart clears
// both; the persistent relay queue remains the durable delivery state, and no database field is added.
type Book struct {
	mu        sync.Mutex
	now       func() time.Time
	pair      map[pairKey][]time.Time
	global    []time.Time
	delivered map[dedupeKey]deliveredAlert
}

// Token refunds an accepted reservation when persistence fails outright.
type Token struct {
	pair pairKey
	at   time.Time
}

// SetClock makes b read now in tests; nil restores time.Now.
func (b *Book) SetClock(now func() time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = now
}

// Clock returns the book's current UTC time.
func (b *Book) Clock() time.Time {
	b.mu.Lock()
	now := b.now
	b.mu.Unlock()
	if now != nil {
		return now().UTC()
	}
	return time.Now().UTC()
}

func pruneAlertTimes(times []time.Time, cutoff time.Time) []time.Time {
	keep := times[:0]
	for _, at := range times {
		if at.After(cutoff) {
			keep = append(keep, at)
		}
	}
	for i := len(keep); i < len(times); i++ {
		times[i] = time.Time{} // do not retain expired time values in a reused backing array
	}
	return keep
}

func retryAfter(oldest, now time.Time) int {
	wait := oldest.Add(RateWindow).Sub(now)
	if wait <= 0 {
		return 1
	}
	return max(1, int((wait+time.Second-1)/time.Second))
}

// Reserve accepts one alert for (source, target) unless either sliding window is full. The returned seconds are the
// wait until the oldest event leaves the window.
func (b *Book) Reserve(source, target string, now time.Time) (Token, int, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cutoff := now.Add(-RateWindow)
	if b.pair == nil {
		b.pair = map[pairKey][]time.Time{}
	}
	pk := pairKey{source: source, target: target}
	pt := pruneAlertTimes(b.pair[pk], cutoff)
	gt := pruneAlertTimes(b.global, cutoff)
	// Persist pruning before either early refusal: an expired slice must not stay in the map or global window, and
	// refused calls must never append another active timestamp.
	if len(pt) == 0 {
		delete(b.pair, pk)
	} else {
		b.pair[pk] = pt
	}
	b.global = gt
	for other, times := range b.pair {
		if other == pk {
			continue
		}
		kept := pruneAlertTimes(times, cutoff)
		if len(kept) == 0 {
			delete(b.pair, other)
		} else {
			b.pair[other] = kept
		}
	}
	if len(pt) >= PairMax {
		return Token{}, retryAfter(pt[0], now), true
	}
	if len(gt) >= GlobalMax {
		return Token{}, retryAfter(gt[0], now), true
	}
	b.pair[pk] = append(pt, now)
	b.global = append(gt, now)
	return Token{pair: pk, at: now}, 0, false
}

// Refund removes a reservation whose alert was not persisted or delivered. The zero token does nothing.
func (b *Book) Refund(tok Token) {
	if tok.at.IsZero() {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	drop := func(times []time.Time) []time.Time {
		for i := len(times) - 1; i >= 0; i-- {
			if times[i].Equal(tok.at) {
				return append(times[:i], times[i+1:]...)
			}
		}
		return times
	}
	if pt := drop(b.pair[tok.pair]); len(pt) == 0 {
		delete(b.pair, tok.pair)
	} else {
		b.pair[tok.pair] = pt
	}
	b.global = drop(b.global)
}

// Duplicate reports whether the same (target, source, key) was delivered within Cooldown and the new severity does
// not outrank the delivered one. A warning -> critical upgrade is allowed; equal or downgraded severity is suppressed.
func (b *Book) Duplicate(target, source, key, severity string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.delivered == nil {
		return false
	}
	dk := dedupeKey{target: target, source: source, key: key}
	last, ok := b.delivered[dk]
	if !ok {
		return false
	}
	if now.Sub(last.at) >= Cooldown {
		delete(b.delivered, dk)
		return false
	}
	return severityRank(severity) <= severityRank(last.severity)
}

// MarkDelivered records that the relay actually put an alert into the target conversation.
func (b *Book) MarkDelivered(target, source, key, severity string, now time.Time) {
	if key == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.delivered == nil {
		b.delivered = map[dedupeKey]deliveredAlert{}
	}
	for dk, last := range b.delivered {
		if now.Sub(last.at) >= Cooldown {
			delete(b.delivered, dk)
		}
	}
	b.delivered[dedupeKey{target: target, source: source, key: key}] = deliveredAlert{at: now, severity: severity}
}

func severityRank(severity string) int {
	if severity == "critical" {
		return 2
	}
	return 1
}

package supervisequeue

import (
	"maps"
	"time"
)

// LeaseIndex is a view of the manager's active and parked installations.
// The caller holds the supervision lock throughout each operation. Neither
// queue reads nor receipt callbacks run under that lock.
type LeaseIndex[H, P any] struct {
	active  map[string]map[time.Time]H
	pending map[string]map[string]P
	key     func(H) (time.Time, string)
	unpack  func(P) (H, bool)
	live    func(H, time.Time) bool
}

func Index[H, P any](active map[string]map[time.Time]H, pending map[string]map[string]P,
	key func(H) (time.Time, string), unpack func(P) (H, bool), live func(H, time.Time) bool) LeaseIndex[H, P] {
	return LeaseIndex[H, P]{active, pending, key, unpack, live}
}

func (l LeaseIndex[H, P]) Each(visit func(H, bool, bool)) {
	for _, active := range l.active {
		for _, h := range active {
			visit(h, false, false)
		}
	}
	for _, pending := range l.pending {
		for _, p := range pending {
			h, queued := l.unpack(p)
			visit(h, true, queued)
		}
	}
}

func (l LeaseIndex[H, P]) Lookup(base, id string) H {
	for _, h := range l.active[base] {
		if _, relay := l.key(h); relay == id {
			return h
		}
	}
	h, _ := l.unpack(l.pending[base][id])
	return h
}

func (l LeaseIndex[H, P]) NextStamp(base string, aggregate H, now time.Time) time.Time {
	latest, _ := l.key(aggregate)
	for _, p := range l.pending[base] {
		h, _ := l.unpack(p)
		if at, _ := l.key(h); at.After(latest) {
			latest = at
		}
	}
	if now.After(latest) {
		return now
	}
	return latest.Add(time.Nanosecond)
}

// Replace installs the new attempt and transfers visibility from the same
// delivery. Keep the parked entry available for rollback until the write succeeds.
func (l LeaseIndex[H, P]) Replace(base string, hold H, now time.Time, inherit func(*H, H), save func() error) error {
	stamp, id := l.key(hold)
	old := l.active[base]
	next := make(map[time.Time]H, len(old)+1)
	for at, h := range old {
		if _, relay := l.key(h); id != "" && id == relay && l.live(h, now) {
			inherit(&hold, h)
		} else {
			next[at] = h
		}
	}
	pending := l.pending[base]
	parked, found := pending[id]
	if h, _ := l.unpack(parked); found && l.live(h, now) {
		inherit(&hold, h)
	}
	next[stamp] = hold
	l.active[base] = next
	delete(pending, id)
	if err := save(); err != nil {
		if found {
			pending[id] = parked
		}
		if old == nil {
			delete(l.active, base)
		} else {
			l.active[base] = old
		}
		return err
	}
	if len(pending) == 0 {
		delete(l.pending, base)
	}
	return nil
}

func (l LeaseIndex[H, P]) Expire(aggregates map[string]H, now time.Time, rebuild func(string, time.Time) bool) (changed, dirty bool) {
	for id, agg := range aggregates {
		prune := !l.live(agg, now)
		for _, h := range l.active[id] {
			if !l.live(h, now) {
				prune = true
				break
			}
		}
		if prune && rebuild(id, now) {
			changed = true
		}
	}
	for id, pending := range l.pending {
		for relay, p := range pending {
			if h, _ := l.unpack(p); !l.live(h, now) {
				delete(pending, relay)
				dirty = true
			}
		}
		if len(pending) == 0 {
			delete(l.pending, id)
		}
	}
	return changed, dirty
}

// Take considers active and pending holds under one observation. A general
// stop may discard an uncertain attempt but cannot claim a queued input.
func (l LeaseIndex[H, P]) Take(base string, at time.Time, exact, retain bool, matches func(H) bool, uncertain map[string]H) (map[time.Time]H, bool) {
	taken := make(map[time.Time]H)
	for stamp, h := range l.active[base] {
		if matches(h) {
			taken[stamp] = h
			if !retain {
				delete(l.active[base], stamp)
			}
		}
	}
	dirty := false
	for id, p := range l.pending[base] {
		h, queued := l.unpack(p)
		if !matches(h) || queued && !at.IsZero() && !exact {
			continue
		}
		stamp, _ := l.key(h)
		if exact {
			taken[stamp] = h
		}
		if retain {
			continue
		}
		dirty = true
		if last, _ := l.key(uncertain[base]); !exact && !at.IsZero() && !queued && stamp.After(last) {
			uncertain[base] = h
		}
		delete(l.pending[base], id)
	}
	if len(l.pending[base]) == 0 {
		delete(l.pending, base)
	}
	if at.IsZero() {
		delete(uncertain, base)
	}
	return taken, dirty
}

// Release lets a competing user input through without surrendering the
// delivery identity needed to settle the earlier supervision round.
func (l LeaseIndex[H, P]) Release(base string, now time.Time, release func(*H) bool, park func(H, bool) P) (changed, dirty bool) {
	for stamp, h := range l.active[base] {
		if _, id := l.key(h); id == "" || !l.live(h, now) {
			delete(l.active[base], stamp)
			changed = true
		} else if release(&h) {
			l.active[base][stamp] = h
			changed = true
		}
	}
	pending := l.pending[base]
	dirty = len(pending) > 0
	maps.DeleteFunc(pending, func(_ string, p P) bool {
		h, _ := l.unpack(p)
		return !l.live(h, now)
	})
	for id, p := range pending {
		h, queued := l.unpack(p)
		release(&h)
		pending[id] = park(h, queued)
	}
	if len(pending) == 0 {
		delete(l.pending, base)
	}
	return changed, dirty
}

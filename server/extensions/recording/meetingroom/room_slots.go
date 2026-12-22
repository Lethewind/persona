package meetingroom

import (
	"sync"
)

// roomRegistry is the in-process per-room coordination book ported from the
// module's roomState: wake channels for room-via routing, the one-ask/one-
// batch slot per recording, ask sources and failed-photo send counts. It is
// safe for concurrent use.
type roomRegistry struct {
	mu         sync.Mutex
	waiters    map[string][]chan struct{}
	turn       map[string]chan struct{}
	sources    map[string][]askSource
	photoTries map[string]int
	bindings   *roomBindings
}

func newRoomRegistry() *roomRegistry {
	return &roomRegistry{
		waiters:    map[string][]chan struct{}{},
		turn:       map[string]chan struct{}{},
		sources:    map[string][]askSource{},
		photoTries: map[string]int{},
		bindings:   newRoomBindings(),
	}
}

// Wait registers a wake channel for recording. The returned cleanup removes
// exactly this channel.
func (r *roomRegistry) Wait(id string) (<-chan struct{}, func()) {
	ch := make(chan struct{})
	r.mu.Lock()
	r.waiters[id] = append(r.waiters[id], ch)
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		list := r.waiters[id]
		for i, c := range list {
			if c == ch {
				r.waiters[id] = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(r.waiters[id]) == 0 {
			delete(r.waiters, id)
		}
	}
}

// Wake closes every waiting channel for id and drops the list. Safe with no
// waiters.
func (r *roomRegistry) Wake(id string) {
	r.mu.Lock()
	list := r.waiters[id]
	delete(r.waiters, id)
	r.mu.Unlock()
	for _, ch := range list {
		close(ch)
	}
}

// Take acquires the per-room slot. ok is false when a slot is already held;
// done is the held slot's channel (closed on release) so a caller can wait.
func (r *roomRegistry) Take(id string) (release func(), done <-chan struct{}, ok bool) {
	ch := make(chan struct{})
	r.mu.Lock()
	if existing, held := r.turn[id]; held {
		r.mu.Unlock()
		return nil, existing, false
	}
	r.turn[id] = ch
	delete(r.sources, id)
	r.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			r.mu.Lock()
			if cur := r.turn[id]; cur == ch {
				delete(r.turn, id)
			}
			r.mu.Unlock()
			close(ch)
		})
	}
	return release, ch, true
}

// Held reports whether a slot is currently held for id.
func (r *roomRegistry) Held(id string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.turn[id]
	return ok
}

// NoteSources records the sources gathered during the current slot. It is a
// no-op when no slot is held.
func (r *roomRegistry) NoteSources(id string, srcs ...askSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, held := r.turn[id]; !held {
		return
	}
	r.sources[id] = append(r.sources[id], srcs...)
}

// TakeSources returns the deduped sources (by Kind+ID), capped at 6, and
// clears them. Ported from roomState.takeSources.
func (r *roomRegistry) TakeSources(id string) []askSource {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw := r.sources[id]
	delete(r.sources, id)
	out := make([]askSource, 0, len(raw))
	seen := map[string]bool{}
	for _, src := range raw {
		key := string(src.Kind) + "\x00" + string(src.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, src)
		if len(out) >= 6 {
			break
		}
	}
	return out
}

// PhotoFailed increments the failed-send count for a client message id and
// returns the new count.
func (r *roomRegistry) PhotoFailed(msgID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.photoTries[msgID]++
	return r.photoTries[msgID]
}

// PhotoSent clears the failed-send count for a client message id.
func (r *roomRegistry) PhotoSent(msgID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.photoTries, msgID)
}

// PhotoTries returns the current failed count.
func (r *roomRegistry) PhotoTries(msgID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.photoTries[msgID]
}

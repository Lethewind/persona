package codexqueue

import (
	"errors"
	"sync"
	"time"
)

type cacheEntry struct {
	at       time.Time
	texts    []string
	revision string
	failures int
	partial  bool // optimistic additions may omit earlier submissions
}

type refresh struct {
	list    func() ([]string, []string, string, error)
	publish func([]string, bool)
	until   time.Time
}

type refreshState struct {
	next  *refresh
	done  chan struct{}
	stale bool
}

// Each process or remote connection owns a separate WireCache.
// WireCache keeps the latest `thread/queue/list` texts per Codex session for its projection, coalescing per-session
// async refreshes and fencing stale responses against newer local writes. Its keys are public session ids, which say the
// Codex home too: threads of two homes can have the same id.
type WireCache[R any] struct {
	initOnce   sync.Once
	mu         sync.Mutex
	m          map[string]cacheEntry
	refreshing map[string]*refreshState
	retired    bool
}

func (q *WireCache[R]) init() {
	q.initOnce.Do(func() {
		q.m = map[string]cacheEntry{}
		q.refreshing = map[string]*refreshState{}
	})
}

// Remember replaces the projected queue texts for a session at now.
func (q *WireCache[R]) Remember(sessionID string, texts []string, now time.Time) {
	q.RememberRevision(sessionID, texts, "", now)
}

// Retire closes this incarnation permanently. It serializes with registration,
// commit and publication, including a reader that has already returned.
func (q *WireCache[R]) Retire() {
	if q == nil {
		return
	}
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.retired = true
	clear(q.m)
	clear(q.refreshing)
}

// Forget invalidates both an in-flight list and notifications from before
// the owner went away. Later notifications can still request a new list.
func (q *WireCache[R]) Forget(sessionID string) {
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.m, sessionID)
	delete(q.refreshing, sessionID)
}

// Only a notification after a local write can request another list.
func (q *WireCache[R]) invalidateLocked(sessionID string) {
	if st := q.refreshing[sessionID]; st != nil {
		st.next = nil
		st.stale = true
	}
}

// RememberRevision stores the identity and texts of the same wire read.
func (q *WireCache[R]) RememberRevision(sessionID string, texts []string, revision string, now time.Time) {
	if sessionID == "" {
		return
	}
	cp := append([]string(nil), texts...)
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.retired {
		return
	}
	q.m[sessionID] = cacheEntry{at: now, texts: cp, revision: revision}
	q.invalidateLocked(sessionID)
}

func withinWindow(at, now time.Time, ttl time.Duration) bool {
	elapsed := now.Sub(at)
	return elapsed >= 0 && elapsed <= ttl
}

// BeginThread records the initial state before the first projection. A new
// thread starts empty. A resumed thread needs a list even without a change
// event. Never overwrite a snapshot or an add that arrived during startup.
func (q *WireCache[R]) BeginThread(sessionID string, resumed bool) {
	if sessionID == "" {
		return
	}
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, known := q.m[sessionID]; !known && !q.retired {
		q.m[sessionID] = cacheEntry{at: time.Now(), partial: resumed}
	}
}

// Append adds one text to a session's fresh projection, dropping expired rows first.
func (q *WireCache[R]) Append(sessionID, text string, now time.Time, ttl time.Duration) {
	if sessionID == "" || text == "" {
		return
	}
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.retired {
		return
	}
	e := q.m[sessionID]
	if e.failures > 0 || e.at.IsZero() || !withinWindow(e.at, now, ttl) {
		e = cacheEntry{partial: true}
	}
	e.revision = "" // Optimistic text has no authoritative submission identity.
	e.at = now
	e.texts = append(append([]string(nil), e.texts...), text)
	q.m[sessionID] = e
	q.invalidateLocked(sessionID)
}

// Cached returns the fresh projected queue texts for sessionID and whether a fresh entry exists.
func (q *WireCache[R]) Cached(sessionID string, now time.Time, ttl time.Duration) ([]string, bool) {
	texts, _, ok := q.CachedRevision(sessionID, now, ttl)
	return texts, ok
}

// CachedRevision reads both parts under the same lock.
func (q *WireCache[R]) CachedRevision(sessionID string, now time.Time, ttl time.Duration) ([]string, string, bool) {
	if sessionID == "" {
		return nil, "", false
	}
	q.init()
	q.mu.Lock()
	e, ok := q.m[sessionID]
	q.mu.Unlock()
	if !ok || e.failures != 0 || !withinWindow(e.at, now, ttl) {
		return nil, "", false
	}
	return append([]string(nil), e.texts...), e.revision, true
}

// ActiveRefreshDone returns the completion channel for an in-flight refresh of sessionID, if any.
func (q *WireCache[R]) ActiveRefreshDone(sessionID string) <-chan struct{} {
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	if st := q.refreshing[sessionID]; st != nil {
		return st.done
	}
	return nil
}

// Refresh schedules or coalesces an async wire refresh for sessionID.
func (q *WireCache[R]) Refresh(
	sessionID string,
	remote R,
	list func(R, string) ([]string, []string, error),
	onCommitted func(R, []string),
) {
	if list == nil {
		return
	}
	q.RefreshRevision(sessionID, remote, func(r R, id string) ([]string, []string, string, error) {
		texts, ids, err := list(r, id)
		return texts, ids, "", err
	}, func(r R, ids []string, ok bool) {
		if ok && onCommitted != nil {
			onCommitted(r, ids)
		}
	})
}

// ListTimeout bounds a wire read and the time a live projection may bridge
// the TTL while waiting for that read. Cached and Append keep the strict TTL.
const ListTimeout = 8 * time.Second

// Displayed is the expected head for comparison with Send now's mandatory
// wire read, including the short interval a user can see it during renewal.
func (q *WireCache[R]) Displayed(sessionID string, ttl time.Duration) ([]string, string, bool) {
	return q.CachedRevision(sessionID, time.Now(), ttl+ListTimeout)
}

// Project is a memory-only list pass. A failed read drops the payload, but
// retains evidence of an unresolved queue. A live owner may retry on subsequent
// passes after 2, 4 and 8 seconds. A change notification always bypasses backoff.
// publish runs under the cache lock and must only enqueue work or update local
// tracking. It must never acquire an owner lock or call back into the cache.
func (q *WireCache[R]) Project(sessionID string, ttl time.Duration, nativePending bool, list func() ([]string, []string, string, error), publish func([]string, bool)) ([]string, string, bool) {
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.retired || sessionID == "" {
		return nil, "", false
	}
	e, known := q.m[sessionID]
	now := time.Now()
	if e.failures > 0 {
		if list != nil && e.failures <= 3 && now.Sub(e.at) >= time.Second<<e.failures && q.refreshing[sessionID] == nil {
			q.startLocked(sessionID, refresh{list: list, publish: publish, until: now.Add(ListTimeout)})
		}
		return nil, "", true
	}
	if e.partial || !known && q.refreshing[sessionID] != nil {
		// An add proves membership, not completeness. The owner schedules a
		// post-add refresh. A silent handoff needs its first read here.
		if list != nil && q.refreshing[sessionID] == nil {
			q.startLocked(sessionID, refresh{list: list, publish: publish, until: now.Add(ListTimeout)})
		}
		if withinWindow(e.at, now, ttl) {
			return append([]string(nil), e.texts...), "", true
		}
		return nil, "", true
	}
	if len(e.texts) == 0 {
		// A fresh empty wire list supersedes older screen and database rows.
		if known && withinWindow(e.at, now, ttl) {
			return []string{}, "", false
		}
		if nativePending && list != nil && q.refreshing[sessionID] == nil {
			q.startLocked(sessionID, refresh{list: list, publish: publish, until: now.Add(ListTimeout)})
		}
		return nil, "", nativePending
	}
	if !withinWindow(e.at, now, ttl+ListTimeout) {
		q.m[sessionID] = cacheEntry{at: now, failures: 1}
		return nil, "", true
	}
	if list != nil && now.Sub(e.at) >= ttl-ListTimeout && q.refreshing[sessionID] == nil {
		q.startLocked(sessionID, refresh{list: list, publish: publish, until: e.at.Add(ttl + ListTimeout)})
	}
	return append([]string(nil), e.texts...), e.revision, false
}

// RefreshRevision commits the revision and texts from the same list.
func (q *WireCache[R]) RefreshRevision(sessionID string, remote R, list func(R, string) ([]string, []string, string, error), onCommitted func(R, []string, bool)) {
	if sessionID == "" || list == nil {
		return
	}
	job := refresh{
		list: func() ([]string, []string, string, error) { return list(remote, sessionID) },
		publish: func(ids []string, ok bool) {
			if onCommitted != nil {
				onCommitted(remote, ids, ok)
			}
		},
	}
	q.init()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.retired {
		return
	}
	if st := q.refreshing[sessionID]; st != nil {
		// Keep the latest reader and its callback together: a notification
		// may supersede a list pass, or arrive on a replacement connection.
		st.next = &job
		return
	}
	q.startLocked(sessionID, job)
}

// Fail only this read. In particular, an invalidation that raced it still
// owns the next read and its own completion callback.
func (job refresh) read() (texts, ids []string, revision string, err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("queue list panicked")
		}
	}()
	return job.list()
}

func (q *WireCache[R]) startLocked(sessionID string, job refresh) {
	st := &refreshState{done: make(chan struct{})}
	q.refreshing[sessionID] = st
	go func() {
		defer close(st.done)
		for {
			texts, ids, revision, err := job.read()
			q.mu.Lock()
			if q.refreshing[sessionID] != st {
				q.mu.Unlock()
				return
			}
			if st.next != nil {
				job, st.next = *st.next, nil
				st.stale = false
				q.mu.Unlock()
				continue
			}
			defer q.mu.Unlock()
			delete(q.refreshing, sessionID)
			if st.stale {
				return
			}
			now := time.Now()
			ok := err == nil && (job.until.IsZero() || !now.After(job.until))
			if ok {
				q.m[sessionID] = cacheEntry{at: now, revision: revision, texts: append([]string(nil), texts...)}
			} else {
				q.m[sessionID] = cacheEntry{at: now, failures: q.m[sessionID].failures + 1}
			}
			if job.publish != nil {
				job.publish(ids, ok)
			}
			return
		}
	}()
}

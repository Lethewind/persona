package cache

import (
	"container/list"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"time"
)

type Reading[T any, P ~string] struct {
	Data  *T
	Issue P
	Stale bool
	At    time.Time
}

type Record[T any] struct {
	Scope string    `json:"scope"`
	At    time.Time `json:"at"`
	Data  *T        `json:"data"`

	staleShown bool
}

type ViewReadKey struct{}

type Env[P ~string] struct {
	Disk                                    *Disk
	Work                                    *Work
	Now                                     func() time.Time
	MaxStaleAge, RetryDelay, RefreshTimeout time.Duration
	Temporary                               func(P) bool
	Interrupted                             func(error) P
	Empty, Canceled, DiscardAll             P
	OnChange                                func()
}

// The gate coalesces refreshes. Readers can use the snapshot while another
// caller holds the gate to fetch or persist an update.
type Slot[T any, P ~string] struct {
	Env[P]
	name       string
	gate       chan struct{}
	mu         sync.Mutex
	loaded     bool
	epoch      uint64
	record     Record[T]
	MergeStale func(current, previous *T) *T
	IsFresh    func(*T) bool
	retryScope string
	retryAt    time.Time
	failedRead Reading[T, P]
}

func NewSlot[T any, P ~string](env Env[P], name string) *Slot[T, P] {
	return &Slot[T, P]{Env: env, name: name, gate: make(chan struct{}, 1)}
}

func (s *Slot[T, P]) Read(ctx context.Context, scope string, ttl time.Duration, refresh bool, fetch func(context.Context) (*T, P)) Reading[T, P] {
	return s.readWith(ctx, scope, ttl, refresh, s.MaxStaleAge, s.Work != nil, fetch)
}

// Some tool reads verify account ownership or friend membership before making
// further requests. They can reuse a fresh record and wait for any refresh.
func (s *Slot[T, P]) ReadThrough(ctx context.Context, scope string, ttl time.Duration, refresh bool,
	staleLimit time.Duration, fetch func(context.Context) (*T, P)) Reading[T, P] {
	return s.readWith(ctx, scope, ttl, refresh, staleLimit, false, fetch)
}

func (s *Slot[T, P]) readWith(ctx context.Context, scope string, ttl time.Duration, refresh bool, staleLimit time.Duration,
	swr bool, fetch func(context.Context) (*T, P)) Reading[T, P] {
	viewRead := ctx.Value(ViewReadKey{}) == true
	if !refresh {
		if out, epoch, ready, revalidate := s.cached(scope, ttl, staleLimit, swr, viewRead); ready {
			if out.Data != nil {
				s.Disk.Touch(s.name, epoch)
			}
			if revalidate {
				s.refresh(scope, ttl, epoch, fetch)
			}
			return out
		}
	}

	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return s.interrupted(scope, staleLimit, s.Interrupted(ctx.Err()), viewRead)
	}
	if !refresh {
		if out, epoch, ready, _ := s.cached(scope, ttl, staleLimit, false, viewRead); ready {
			if out.Data != nil {
				s.Disk.Touch(s.name, epoch)
			}
			return out
		}
	}
	if ctx.Err() != nil {
		return s.interrupted(scope, staleLimit, s.Interrupted(ctx.Err()), viewRead)
	}
	epoch := s.Disk.Generation()
	data, issue := fetch(ctx)
	out, _ := s.update(scope, epoch, data, issue, staleLimit, false)
	return out
}

func (s *Slot[T, P]) refresh(scope string, ttl time.Duration, epoch uint64, fetch func(context.Context) (*T, P)) {
	select {
	case s.gate <- struct{}{}:
	default:
		return
	}
	if !s.Work.Start(func(ctx context.Context) {
		defer func() { <-s.gate }()
		if _, current, _, revalidate := s.cached(scope, ttl, s.MaxStaleAge, true, false); current != epoch || !revalidate {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, s.RefreshTimeout)
		defer cancel()
		data, issue := fetch(ctx)
		if _, invalidate := s.update(scope, epoch, data, issue, s.MaxStaleAge, true); invalidate {
			s.OnChange()
		}
	}) {
		<-s.gate
	}
}

func (s *Slot[T, P]) loadLocked() {
	epoch := s.Disk.Generation()
	if s.loaded && s.epoch == epoch {
		return
	}
	s.record = Record[T]{}
	s.retryScope, s.retryAt, s.failedRead = "", time.Time{}, Reading[T, P]{}
	if raw := s.Disk.Read(s.name, epoch); raw != nil {
		var record Record[T]
		if json.Unmarshal(raw, &record) == nil {
			s.record = record
		}
	}
	s.loaded, s.epoch = true, epoch
}

func (s *Slot[T, P]) cached(scope string, ttl, staleLimit time.Duration, swr, viewRead bool) (out Reading[T, P], epoch uint64, ready, revalidate bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	now := s.Now()
	if s.retryScope == scope && !s.retryAt.IsZero() {
		if now.Before(s.retryAt) {
			out = s.failedRead
			if s.Temporary(out.Issue) {
				out = s.withStaleLocked(scope, staleLimit, out, viewRead)
			}
			return out, s.epoch, true, false
		}
	} else if age := now.Sub(s.record.At); s.record.Scope == scope && s.record.Data != nil &&
		age >= 0 && age < ttl && (s.IsFresh == nil || s.IsFresh(s.record.Data)) {
		return Reading[T, P]{Data: s.record.Data, At: s.record.At}, s.epoch, true, false
	}
	if swr {
		out = s.withStaleLocked(scope, staleLimit, s.failedForScope(scope), viewRead)
		if out.Stale {
			return out, s.epoch, true, true
		}
	}
	return Reading[T, P]{}, s.epoch, false, false
}

func (s *Slot[T, P]) failedForScope(scope string) Reading[T, P] {
	if s.retryScope == scope && s.Temporary(s.failedRead.Issue) {
		// Reuse a prior error to label the snapshot while retrying.
		return Reading[T, P]{Issue: s.failedRead.Issue}
	}
	return Reading[T, P]{}
}

func (s *Slot[T, P]) InterruptedRead(scope string, issue P) Reading[T, P] {
	return s.interrupted(scope, s.MaxStaleAge, issue, false)
}

func (s *Slot[T, P]) interrupted(scope string, staleLimit time.Duration, issue P, viewRead bool) Reading[T, P] {
	out := Reading[T, P]{Issue: issue}
	if !s.Temporary(issue) {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	return s.withStaleLocked(scope, staleLimit, out, viewRead)
}

func (s *Slot[T, P]) withStaleLocked(scope string, staleLimit time.Duration, out Reading[T, P], viewRead bool) Reading[T, P] {
	age := s.Now().Sub(s.record.At)
	if staleLimit <= 0 || s.record.Scope != scope || s.record.Data == nil || age < 0 || age > staleLimit {
		return out
	}
	snapshot := s.record.Data
	if out.Data != nil {
		if s.MergeStale == nil {
			return out
		}
		snapshot = s.MergeStale(out.Data, snapshot)
		if snapshot == nil {
			return out
		}
	}
	if viewRead {
		s.record.staleShown = true
	}
	return Reading[T, P]{Data: snapshot, Issue: out.Issue, Stale: true, At: s.record.At}
}

func (s *Slot[T, P]) update(scope string, epoch uint64, data *T, issue P, staleLimit time.Duration, background bool) (Reading[T, P], bool) {
	s.mu.Lock()
	s.loadLocked()
	if issue == "" && data == nil {
		issue = s.Empty
	}
	out := Reading[T, P]{Data: data, Issue: issue}
	if s.epoch != epoch || issue == s.Canceled {
		s.mu.Unlock()
		return out, false
	}
	if issue == "" {
		prior := s.record
		recovered := s.retryScope == scope && s.failedRead.Issue != ""
		record := Record[T]{Scope: scope, At: s.Now(), Data: data}
		s.record = record
		s.retryAt, s.failedRead = time.Time{}, Reading[T, P]{}
		s.mu.Unlock()
		if raw, err := json.Marshal(record); err == nil {
			s.Disk.Write(s.name, epoch, raw)
		}
		clearLabel := prior.staleShown && (s.IsFresh == nil || s.IsFresh(data))
		invalidate := background && (clearLabel || recovered || prior.Scope != scope || !reflect.DeepEqual(prior.Data, data))
		return Reading[T, P]{Data: data, At: record.At}, invalidate && epoch == s.Disk.Generation()
	}
	s.retryScope, s.retryAt, s.failedRead = scope, s.Now().Add(s.RetryDelay), out
	if s.Temporary(issue) {
		out = s.withStaleLocked(scope, staleLimit, out, false)
		s.mu.Unlock()
		return out, false
	}

	remove := s.record.Scope == scope || issue == s.DiscardAll
	changed := remove && s.record.Data != nil
	if remove {
		s.record = Record[T]{}
	}
	s.mu.Unlock()
	if remove {
		s.Disk.Remove(s.name, epoch)
	}
	return out, background && changed && epoch == s.Disk.Generation()
}

// peek supplies previously observed values without starting network work.
func (s *Slot[T, P]) Peek(scope string, maxAge time.Duration) *T {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	age := s.Now().Sub(s.record.At)
	if s.record.Scope == scope && age >= 0 && age <= maxAge {
		return s.record.Data
	}
	return nil
}

func (s *Slot[T, P]) Snapshot() Record[T] {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadLocked()
	return s.record
}

// Keyed bounds the in-memory slots independently of the shared disk LRU.
// Active reads stay pinned so per-key refreshes cannot be duplicated by eviction.
type Keyed[T any, P ~string] struct {
	Env[P]
	kind  string
	limit int
	mu    sync.Mutex
	slots map[string]*list.Element
	lru   list.List
}

type keyedSlot[T any, P ~string] struct {
	key   string
	slot  *Slot[T, P]
	users int
}

func NewKeyed[T any, P ~string](env Env[P], kind string, limit int) Keyed[T, P] {
	return Keyed[T, P]{Env: env, kind: kind, limit: limit, slots: make(map[string]*list.Element)}
}

func (c *Keyed[T, P]) Peek(key string, maxAge time.Duration) *T {
	c.mu.Lock()
	element := c.slots[key]
	c.mu.Unlock()
	if element != nil {
		return element.Value.(*keyedSlot[T, P]).slot.Peek(key, maxAge)
	}
	return NewSlot[T](c.Env, KeyedName(c.kind, key)).Peek(key, maxAge)
}

func (c *Keyed[T, P]) Read(ctx context.Context, key string, ttl time.Duration, refresh bool,
	fetch func(context.Context) (*T, P)) Reading[T, P] {
	c.mu.Lock()
	element := c.slots[key]
	if element == nil {
		entry := &keyedSlot[T, P]{key: key, slot: NewSlot[T](c.Env, KeyedName(c.kind, key))}
		element = c.lru.PushBack(entry)
		c.slots[key] = element
	}
	c.lru.MoveToBack(element)
	entry := element.Value.(*keyedSlot[T, P])
	entry.users++
	c.trim()
	c.mu.Unlock()

	out := entry.slot.Read(ctx, key, ttl, refresh, fetch)
	c.mu.Lock()
	entry.users--
	c.trim()
	c.mu.Unlock()
	return out
}

func (c *Keyed[T, P]) trim() {
	for item := c.lru.Front(); item != nil && len(c.slots) > c.limit; {
		next := item.Next()
		entry := item.Value.(*keyedSlot[T, P])
		if entry.users == 0 && len(entry.slot.gate) == 0 {
			delete(c.slots, entry.key)
			c.lru.Remove(item)
		}
		item = next
	}
}

// visitSnapshots reads existing records of this kind across cache keys. It
// starts no refreshes and does not add slots or promote a disk scan in the LRU.
func (c *Keyed[T, P]) VisitSnapshots(prefix string, visit func(string, Record[T])) {
	now, epoch := c.Now(), c.Disk.Generation()
	use := func(record Record[T]) {
		age := now.Sub(record.At)
		if key, ok := strings.CutPrefix(record.Scope, prefix); ok && record.Data != nil && age >= 0 && age <= c.MaxStaleAge {
			visit(key, record)
		}
	}
	c.mu.Lock()
	slots := make(map[string]*Slot[T, P], len(c.slots))
	for key, item := range c.slots {
		if strings.HasPrefix(key, prefix) {
			slot := item.Value.(*keyedSlot[T, P]).slot
			slots[slot.name] = slot
		}
	}
	c.mu.Unlock()
	for _, slot := range slots {
		use(slot.Snapshot())
	}
	for _, name := range c.Disk.names(c.kind) {
		if slots[name] != nil {
			continue
		}
		var record Record[T]
		if raw := c.Disk.readFile(name, epoch, false); raw != nil && json.Unmarshal(raw, &record) == nil {
			use(record)
		}
	}
}

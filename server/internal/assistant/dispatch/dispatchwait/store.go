package dispatchwait

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrNotFound means no durable record exists for the key.
var ErrNotFound = errors.New("dispatchwait: wait record not found")

// Store is the durable persistence seam the hub assembly implements with its transactional store. Every mutation
// must be atomic: InsertIfAbsent wins the unique wait key, and UpdateCAS applies the change only when the stored
// record still matches the caller's expectation. The package never writes database rows itself.
type Store interface {
	// Load returns the record for key, or ErrNotFound.
	Load(ctx context.Context, key string) (*Record, error)
	// InsertIfAbsent stores rec when its key is absent. It returns the stored record and inserted=true when this
	// call won; when the key already exists it returns that record and inserted=false without changing it.
	InsertIfAbsent(ctx context.Context, rec *Record) (stored *Record, inserted bool, err error)
	// UpdateCAS runs mutate on the current record and persists it only when expectUpdatedAt equals the stored
	// UpdatedAt (or expectUpdatedAt is zero, meaning any current version). It returns the updated record and
	// changed=false when the expectation lost. mutate returns false to abort without writing.
	UpdateCAS(ctx context.Context, key string, expectUpdatedAt time.Time, mutate func(*Record) (bool, error)) (rec *Record, changed bool, err error)
	// ListOpen returns every record that has not reached a terminal outcome, for restart recovery.
	ListOpen(ctx context.Context) ([]*Record, error)
}

// MemoryStore is a mutex-protected in-process Store. It is the test double and the single-process fallback; the
// hub wires its Postgres-backed implementation for production durability.
type MemoryStore struct {
	mu      sync.Mutex
	records map[string]*Record
}

// NewMemoryStore creates an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{records: map[string]*Record{}}
}

// Load implements Store.
func (s *MemoryStore) Load(_ context.Context, key string) (*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	if !ok {
		return nil, ErrNotFound
	}
	return cloneRecord(rec), nil
}

// InsertIfAbsent implements Store.
func (s *MemoryStore) InsertIfAbsent(_ context.Context, rec *Record) (*Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.records[rec.Key]; ok {
		return cloneRecord(existing), false, nil
	}
	cp := cloneRecord(rec)
	s.records[rec.Key] = cp
	return cloneRecord(cp), true, nil
}

// UpdateCAS implements Store.
func (s *MemoryStore) UpdateCAS(_ context.Context, key string, expect time.Time, mutate func(*Record) (bool, error)) (*Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[key]
	if !ok {
		return nil, false, ErrNotFound
	}
	if !expect.IsZero() && !rec.UpdatedAt.Equal(expect) {
		return cloneRecord(rec), false, nil
	}
	cp := cloneRecord(rec)
	ok2, err := mutate(cp)
	if err != nil {
		return nil, false, err
	}
	if !ok2 {
		return cloneRecord(rec), false, nil
	}
	// The mutator owns the new UpdatedAt (the service stamps its injected clock); when it leaves the
	// timestamp unchanged, advance a nanosecond so the CAS version still moves.
	if !cp.UpdatedAt.After(rec.UpdatedAt) {
		cp.UpdatedAt = rec.UpdatedAt.Add(time.Nanosecond)
	}
	s.records[key] = cp
	return cloneRecord(cp), true, nil
}

// ListOpen implements Store.
func (s *MemoryStore) ListOpen(_ context.Context) ([]*Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Record, 0, len(s.records))
	for _, rec := range s.records {
		if rec.Outcome == OutcomeOpen {
			out = append(out, cloneRecord(rec))
		}
	}
	return out, nil
}

// All returns every record (test inspection only).
func (s *MemoryStore) All() []*Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Record, 0, len(s.records))
	for _, rec := range s.records {
		out = append(out, cloneRecord(rec))
	}
	return out
}

func cloneRecord(r *Record) *Record {
	if r == nil {
		return nil
	}
	cp := *r
	if r.ConsumedEvents != nil {
		cp.ConsumedEvents = append([]EventID(nil), r.ConsumedEvents...)
	}
	cp.Condition = r.Condition
	return &cp
}

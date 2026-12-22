package dispatchcontrol

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/db"
	"sync"
	"testing"
	"time"
)

var _ WaitDB = (*db.DB)(nil)

type revisionDB struct {
	mu  sync.Mutex
	raw json.RawMessage
	rev int64
	key string
}

func (m *revisionDB) SettingWithRevision(_ context.Context, k string, v any) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.key != k {
		return 0, false, nil
	}
	return m.rev, true, json.Unmarshal(m.raw, v)
}
func (m *revisionDB) CompareSettingRevision(_ context.Context, k string, r int64, v any) (int64, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rev != r {
		return m.rev, false, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return 0, false, err
	}
	m.raw = b
	m.key = k
	m.rev++
	return m.rev, true, nil
}
func (m *revisionDB) SettingsPrefix(context.Context, string) (map[string]json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return map[string]json.RawMessage{m.key: m.raw}, nil
}

func TestDispatchWaitOneWinner(t *testing.T) {
	type record struct {
		Key   string
		Stamp time.Time
		Hit   bool
	}
	st := &revisionDB{}
	open := func() *WaitStore[record] {
		s, err := NewWaitStore(st, errors.New("missing"), func(r *record) (string, *time.Time, bool) { return r.Key, &r.Stamp, !r.Hit })
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open()
	ctx := t.Context()
	initial := record{Key: "dw1_0123456789abcdef0123456789abcdef", Stamp: time.Now().UTC()}
	if _, ok, err := s.InsertIfAbsent(ctx, &initial); !ok || err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.InsertIfAbsent(ctx, &initial); ok || err != nil {
		t.Fatal("duplicate registration", err)
	}
	if rows, err := open().ListOpen(ctx); err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	results := make(chan bool, 16)
	for i := 0; i < cap(results); i++ {
		go func() {
			_, won, err := s.UpdateCAS(ctx, initial.Key, initial.Stamp, func(r *record) (bool, error) { r.Hit = true; return true, nil })
			if err != nil {
				t.Error(err)
			}
			results <- won
		}()
	}
	wins := 0
	for i := 0; i < cap(results); i++ {
		if <-results {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("%d winners", wins)
	}
	if rows, err := open().ListOpen(ctx); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

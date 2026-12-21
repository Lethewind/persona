package dispatchcontrol

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// WaitDB is the manager database's revisioned JSON storage. Writer leases and
// revision checks are enforced by the same Postgres transaction.
type WaitDB interface {
	SettingWithRevision(context.Context, string, any) (int64, bool, error)
	CompareSettingRevision(context.Context, string, int64, any) (int64, bool, error)
	SettingsPrefix(context.Context, string) (map[string]json.RawMessage, error)
}

const waitPrefix = "assistant.dispatch_wait/"

var waitKey = lazyre.New("^dw1_[a-f0-9]{32}$")

// WaitStore adapts the wait component's own record type without importing an
// unmerged producer. The record contains the durable outcome and wake ID.
type WaitStore[T any] struct {
	db      WaitDB
	missing error
	fields  func(*T) (key string, updated *time.Time, open bool)
}

func NewWaitStore[T any](db WaitDB, missing error, fields func(*T) (string, *time.Time, bool)) (*WaitStore[T], error) {
	if db == nil || missing == nil || fields == nil {
		return nil, ErrRejected
	}
	return &WaitStore[T]{db, missing, fields}, nil
}

func (s *WaitStore[T]) load(ctx context.Context, key string) (*T, int64, error) {
	if !waitKey.MatchString(key) {
		return nil, 0, ErrRejected
	}
	var rec T
	rev, ok, err := s.db.SettingWithRevision(ctx, waitPrefix+key, &rec)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, s.missing
	}
	if k, stamp, _ := s.fields(&rec); k != key || stamp == nil || stamp.IsZero() {
		return nil, 0, ErrRejected
	}
	return &rec, rev, nil
}

func (s *WaitStore[T]) Load(ctx context.Context, key string) (*T, error) {
	r, _, err := s.load(ctx, key)
	return r, err
}

func (s *WaitStore[T]) InsertIfAbsent(ctx context.Context, rec *T) (*T, bool, error) {
	if rec == nil {
		return nil, false, ErrRejected
	}
	key, stamp, open := s.fields(rec)
	if !waitKey.MatchString(key) || stamp == nil || stamp.IsZero() || !open {
		return nil, false, ErrRejected
	}
	_, won, err := s.db.CompareSettingRevision(ctx, waitPrefix+key, 0, rec)
	if err != nil {
		return nil, false, err
	}
	if won {
		return rec, true, nil
	}
	old, err := s.Load(ctx, key)
	return old, false, err
}

func (s *WaitStore[T]) UpdateCAS(ctx context.Context, key string, expect time.Time, mutate func(*T) (bool, error)) (*T, bool, error) {
	rec, rev, err := s.load(ctx, key)
	if err != nil {
		return nil, false, err
	}
	_, stamp, open := s.fields(rec)
	if !open || !expect.IsZero() && !stamp.Equal(expect) {
		return rec, false, nil
	}
	before := *stamp
	changed, err := mutate(rec)
	if err != nil {
		return nil, false, err
	}
	if changed {
		k, next, _ := s.fields(rec)
		if k != key || next == nil {
			return nil, false, ErrRejected
		}
		if !next.After(before) {
			*next = before.Add(time.Nanosecond)
		}
		_, won, err := s.db.CompareSettingRevision(ctx, waitPrefix+key, rev, rec)
		if err != nil {
			return nil, false, err
		}
		if won {
			return rec, true, nil
		}
	}
	current, err := s.Load(ctx, key)
	return current, false, err
}

func (s *WaitStore[T]) ListOpen(ctx context.Context) ([]*T, error) {
	values, err := s.db.SettingsPrefix(ctx, waitPrefix)
	if err != nil {
		return nil, err
	}
	var rows []*T
	for key, raw := range values {
		var rec T
		if err := json.Unmarshal(raw, &rec); err != nil {
			return nil, err
		}
		k, stamp, open := s.fields(&rec)
		if !waitKey.MatchString(k) || waitPrefix+k != key || stamp == nil || stamp.IsZero() {
			return nil, ErrRejected
		}
		if open {
			rows = append(rows, &rec)
		}
	}
	return rows, nil
}

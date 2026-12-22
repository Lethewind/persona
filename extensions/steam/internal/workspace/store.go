package workspace

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona-extensions/extensions/steam/internal/local"
)

var ErrNotFound = errors.New("workspace object not found")

type Store[T any] struct {
	file        *local.File[json.RawMessage]
	AfterCommit func()
}

func NewStore[T any](dataDir, name string) *Store[T] {
	return &Store[T]{file: local.New[json.RawMessage](dataDir, name)}
}

func loadRecord[T any](entries map[string]json.RawMessage, caller Scope, target ObjectRef) (RecordEnvelope[T], error) {
	var record RecordEnvelope[T]
	if !target.Scope().Allows(caller) {
		return record, ErrScope
	}
	raw, found := entries[target.String()]
	if !found {
		return record, nil
	}
	if err := json.Unmarshal(raw, &record); err != nil || record.Revision == 0 {
		return RecordEnvelope[T]{}, errors.New("invalid workspace record")
	}
	return record, nil
}

func (store *Store[T]) Read(caller Scope, target ObjectRef) (T, Revision, error) {
	var record RecordEnvelope[T]
	var readErr error
	err := store.file.View(func(entries map[string]json.RawMessage) {
		record, readErr = loadRecord[T](entries, caller, target)
	})
	if err != nil {
		return record.Value, 0, err
	}
	if readErr == nil && record.Revision == 0 {
		readErr = ErrNotFound
	}
	return record.Value, record.Revision, readErr
}

func (store *Store[T]) ViewScope(caller Scope, visit func(ObjectRef, T, Revision)) error {
	if caller == (Scope{}) {
		return ErrScope
	}
	return store.file.View(func(entries map[string]json.RawMessage) {
		for key := range entries {
			target, err := ParseObjectRef(caller, key)
			if err != nil || !SameScope(caller, target.Scope()) {
				continue
			}
			record, err := loadRecord[T](entries, caller, target)
			if err == nil {
				visit(target, record.Value, record.Revision)
			}
		}
	})
}

func Commit[T, Op any](store *Store[T], caller Scope, target ObjectRef, edit Edit[Op], apply func(*T, Op) (ChangeSummary, error)) (result ChangeSummary, committed bool, err error) {
	err = store.file.Update(func(entries map[string]json.RawMessage) (bool, error) {
		record, err := loadRecord[T](entries, caller, target)
		if err != nil {
			return false, err
		}
		conflict := CheckRevision(record.Revision, edit.ExpectedRevision)
		hash, err := edit.hash()
		if err != nil {
			return false, err
		}
		now := time.Now().UTC()
		if previous, found, err := record.Receipts.lookup(edit.RequestID, hash, now); found || err != nil {
			result = previous
			return false, err
		}
		if conflict != nil {
			return false, conflict
		}
		next, err := record.Revision.next()
		if err != nil {
			return false, err
		}
		change, err := apply(&record.Value, edit.Operation)
		if err != nil {
			return false, err
		}
		record.Revision, change.Revision = next, next
		if err := record.Receipts.record(edit.RequestID, hash, change, now); err != nil {
			return false, err
		}
		raw, err := json.Marshal(record)
		if err != nil {
			return false, err
		}
		entries[target.String()] = raw
		result, committed = change, true
		return true, nil
	})
	if err != nil {
		return ChangeSummary{}, false, err
	}
	if committed && store.AfterCommit != nil {
		store.AfterCommit()
	}
	return result, committed, nil
}

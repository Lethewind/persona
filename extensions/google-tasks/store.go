package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const maxWriteReceipts = 256

type writeReceipt struct {
	Key       string    `json:"key"`
	Status    string    `json:"status"`
	StartedAt time.Time `json:"started_at"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	Text      string    `json:"text,omitempty"`
}

func (r writeReceipt) sortTime() time.Time {
	if !r.UpdatedAt.IsZero() {
		return r.UpdatedAt
	}
	return r.StartedAt
}

type writeStore struct {
	mu      sync.Mutex
	path    string
	entries map[string]writeReceipt
	now     func() time.Time
}

func newWriteStore(path string) *writeStore {
	return &writeStore{
		path:    path,
		entries: map[string]writeReceipt{},
		now:     func() time.Time { return time.Now().UTC() },
	}
}

func (s *writeStore) nowTime() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

func openWriteStore(dir string) (*writeStore, error) {
	if dir == "" {
		return newWriteStore(""), nil
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	s := newWriteStore(filepath.Join(dir, "write-receipts.json"))
	data, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(data) > 2<<20 || json.Unmarshal(data, &s.entries) != nil || s.entries == nil {
		return nil, errors.New("Google Tasks write receipts are invalid; preserve and inspect the extension data")
	}
	for id, r := range s.entries {
		if len(id) == 0 || len(id) > 128 || (r.Status != "pending" && r.Status != "done") {
			return nil, errors.New("Google Tasks write receipts have an invalid entry")
		}
	}
	return s, nil
}

// evictOldestDoneLocked removes the oldest completed ("done") receipts until len(s.entries) < maxWriteReceipts.
// Pending receipts are never evicted. Returns the evicted entries (for rollback on disk write failure) or an error
// when no done receipts are available to evict.
func (s *writeStore) evictOldestDoneLocked() (map[string]writeReceipt, error) {
	if len(s.entries) < maxWriteReceipts {
		return nil, nil
	}
	type cand struct {
		id  string
		rec writeReceipt
	}
	done := make([]cand, 0, len(s.entries))
	for id, r := range s.entries {
		if r.Status == "done" {
			done = append(done, cand{id: id, rec: r})
		}
	}
	need := len(s.entries) - maxWriteReceipts + 1
	if len(done) < need {
		return nil, errors.New("Google Tasks write receipt history is full of pending changes; preserve it before more changes")
	}
	slices.SortFunc(done, func(a, b cand) int {
		if c := a.rec.sortTime().Compare(b.rec.sortTime()); c != 0 {
			return c
		}
		if c := a.rec.StartedAt.Compare(b.rec.StartedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.id, b.id)
	})
	evicted := make(map[string]writeReceipt, need)
	for i := 0; i < need; i++ {
		evicted[done[i].id] = done[i].rec
		delete(s.entries, done[i].id)
	}
	return evicted, nil
}

func (s *writeStore) commit(id, key string, fn func() (string, error)) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous, ok := s.entries[id]; ok {
		if previous.Key != key {
			return "", errors.New("request_id was already used for different task parameters")
		}
		if previous.Status == "done" {
			return previous.Text, nil
		}
		return "", errors.New("the previous Google Tasks change has an unknown outcome; inspect the task before retrying")
	}
	evicted, err := s.evictOldestDoneLocked()
	if err != nil {
		return "", err
	}
	startedAt := s.nowTime()
	s.entries[id] = writeReceipt{Key: key, Status: "pending", StartedAt: startedAt, UpdatedAt: startedAt}
	if err := s.write(); err != nil {
		delete(s.entries, id)
		for k, v := range evicted {
			s.entries[k] = v
		}
		return "", err
	}
	text, err := fn()
	if err != nil {
		return "", fmt.Errorf("Google Tasks change outcome is unknown; inspect it before retrying: %w", err)
	}
	finishedAt := s.nowTime()
	s.entries[id] = writeReceipt{Key: key, Status: "done", StartedAt: startedAt, UpdatedAt: finishedAt, Text: text}
	if err := s.write(); err != nil {
		return "", fmt.Errorf("the Google Tasks change may have completed; inspect it before retrying: %w", err)
	}
	return text, nil
}

func (s *writeStore) write() error {
	if s.path == "" {
		return nil
	}
	data, err := json.Marshal(s.entries)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".write-receipts-*")
	if err != nil {
		return err
	}
	name := f.Name()
	defer os.Remove(name)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, s.path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(s.path)); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

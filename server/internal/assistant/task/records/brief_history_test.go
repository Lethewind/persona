package records

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type historyStore struct {
	BriefStore
	calls          atomic.Int32
	cut            time.Time
	fail           atomic.Bool
	missing        string
	start, release chan struct{}
}

func (s *historyStore) TaskBriefWindow(_ context.Context, cut time.Time) ([]db.TaskBriefRow, map[string]db.TaskBriefHeader, []db.TaskBriefTodoRow, error) {
	s.cut = cut
	cold := map[string]db.TaskBriefHeader{}
	for i := range historyLimit + 1 {
		cold[fmt.Sprint(i)] = db.TaskBriefHeader{Conversations: []string{"origin"}}
	}
	return []db.TaskBriefRow{{ID: "live"}}, cold, []db.TaskBriefTodoRow{{BriefID: "0", TodoID: "first"}}, nil
}

func (s *historyStore) TaskBriefsByID(_ context.Context, ids []string) ([]db.TaskBriefRow, error) {
	s.calls.Add(1)
	if s.start != nil {
		close(s.start)
		<-s.release
	}
	if s.fail.Load() {
		return nil, errors.New("unavailable")
	}
	var rows []db.TaskBriefRow
	for _, id := range ids {
		if id == s.missing {
			continue
		}
		rows = append(rows, db.TaskBriefRow{ID: id, Brief: json.RawMessage(`{"goal":"Publish notes"}`), State: json.RawMessage(`{"log":[{"kind":"scope"}],"result":{"verdict":"accepted"}}`)})
	}
	return rows, nil
}

func TestBriefHistoryReadAndEviction(t *testing.T) {
	s := &historyStore{}
	ctx := t.Context()
	before := time.Now()
	hot, h, links, err := LoadBriefs(ctx, s, func(r db.TaskBriefRow) *db.TaskBriefRow { return &r })
	if err != nil || len(hot) != 1 || hot["live"] == nil || len(links) != 1 || s.calls.Load() != 0 || len(h.cache) != 0 {
		t.Fatalf("startup: %v, %v, %v", hot, links, err)
	}
	if at := s.cut.Add(7 * 24 * time.Hour); at.Before(before) || at.After(time.Now()) {
		t.Fatalf("unexpected cutoff %v", s.cut)
	}
	var mu sync.Mutex
	read := func(id string) *db.TaskBriefRow {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		row, err := h.ReadLocked(ctx, &mu, hot, id)
		if err != nil || row == nil || row.ID != id {
			t.Errorf("read %s: %v, %v", id, row, err)
		}
		return row
	}
	first := read(links[0].BriefID)
	if first == nil || string(first.Brief) != `{"goal":"Publish notes"}` || string(first.State) != `{"log":[{"kind":"scope"}],"result":{"verdict":"accepted"}}` {
		t.Fatalf("incomplete detail: %v", first)
	}
	if read("0") != first || s.calls.Load() != 1 {
		t.Fatal("cache miss on repeat")
	}
	for i := 1; i <= historyLimit; i++ {
		read(fmt.Sprint(i))
	}
	if len(h.cache) != historyLimit || h.cache["0"] != nil || read("0") == first || read("live") != hot["live"] {
		t.Fatal("incorrect eviction or promotion")
	}
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			for j := range historyLimit * 2 {
				read(fmt.Sprint((i + j) % (historyLimit + 1)))
			}
		})
	}
	wg.Wait()
	if len(h.cache) != historyLimit || len(hot) != 1 {
		t.Fatal("concurrent reads exceeded the bound")
	}
}

func TestBriefHistoryBatchAndRetry(t *testing.T) {
	s := &historyStore{}
	var mu sync.Mutex
	hot, h, _, err := LoadBriefs(t.Context(), s, func(r db.TaskBriefRow) *string { return &r.ID })
	if err != nil {
		t.Fatal(err)
	}
	links := map[string]string{"one": "0", "two": "1", "another": "1", "live": "live"}
	s.fail.Store(true)
	if _, err := h.Batch(t.Context(), &mu, hot, links, nil); err == nil {
		t.Fatal("missing read error")
	}
	s.fail.Store(false)
	got, err := h.Batch(t.Context(), &mu, hot, links, map[string]bool{"one": true})
	if err != nil || len(got) != 1 || got["0"] == nil {
		t.Fatalf("selected: %v, %v", got, err)
	}
	got, err = h.Batch(t.Context(), &mu, hot, links, nil)
	if err != nil || len(got) != 2 || got["1"] == nil || s.calls.Load() != 3 {
		t.Fatalf("batch: %v, %v", got, err)
	}
}

func TestBriefHistoryConcurrentPromotion(t *testing.T) {
	s := &historyStore{start: make(chan struct{}), release: make(chan struct{})}
	ctx := t.Context()
	hot, h, _, err := LoadBriefs(ctx, s, func(r db.TaskBriefRow) *string { return &r.ID })
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	done := make(chan *string, 1)
	go func() {
		mu.Lock()
		defer mu.Unlock()
		row, err := h.ReadLocked(ctx, &mu, hot, "0")
		if err != nil {
			t.Error(err)
		}
		done <- row
	}()
	select {
	case <-s.start:
	case <-time.After(5 * time.Second):
		t.Fatal("lookup did not start")
	}
	mu.Lock()
	updated := "changed"
	hot["0"] = &updated
	mu.Unlock()
	close(s.release)
	if got := <-done; got != &updated {
		t.Fatal("late read replaced a newer write")
	}
}

func TestBriefHistoryBatchSkipsInvalidAndMissingRows(t *testing.T) {
	s := &historyStore{missing: "2"}
	hot, h, _, err := LoadBriefs(t.Context(), s, func(r db.TaskBriefRow) *string {
		if r.ID == "1" {
			return nil
		}
		return &r.ID
	})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	links := map[string]string{"valid": "0", "invalid": "1", "absent": "2"}
	got, err := h.Batch(t.Context(), &mu, hot, links, nil)
	if err != nil || len(got) != 1 || got["0"] == nil || *got["0"] != "0" || len(h.cache) != 1 || s.calls.Load() != 1 {
		t.Fatalf("partial read: %v, %v, cache %v", got, err, h.cache)
	}
	mu.Lock()
	_, err = h.ReadLocked(t.Context(), &mu, hot, "1")
	mu.Unlock()
	if err == nil {
		t.Fatal("a single detail read silently accepted an invalid record")
	}
}

func TestBriefHistoryBatchPreservesCacheAndSkipsPromotedBrief(t *testing.T) {
	s := &historyStore{}
	hot, h, _, err := LoadBriefs(t.Context(), s, func(r db.TaskBriefRow) *string { return &r.ID })
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	first := map[string]string{"first": "0"}
	got, err := h.Batch(t.Context(), &mu, hot, first, nil)
	if err != nil || got["0"] == nil {
		t.Fatal(got, err)
	}
	links := map[string]string{}
	for id := range h.headers {
		links[id] = id
	}
	all, err := h.Batch(t.Context(), &mu, hot, links, nil)
	if err != nil || len(all) != historyLimit+1 || len(h.cache) != 1 || h.cache["0"] != got["0"] {
		t.Fatalf("large scan returned %d entries and left %d cached: %v", len(all), len(h.cache), err)
	}
	mu.Lock()
	hot["0"] = got["0"]
	mu.Unlock()
	delete(links, "0")
	if _, err := h.Batch(t.Context(), &mu, hot, links, nil); err != nil || h.cache["0"] != nil {
		t.Fatalf("promoted entry did not leave the FIFO: %v", err)
	}
	s.fail.Store(true)
	if _, err := h.Batch(t.Context(), &mu, hot, first, nil); err != nil || s.calls.Load() != 3 {
		t.Fatalf("promoted entry fetched again: %v, calls %d", err, s.calls.Load())
	}
}

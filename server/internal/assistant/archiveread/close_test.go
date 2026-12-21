package archiveread

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type closeWriter func(any) error

func (w closeWriter) PutSetting(_ context.Context, _ string, v any) error { return w(v) }

func TestClosePublishesAfterCommit(t *testing.T) {
	records := map[string]Record{"one": {Archived: true}, "two": {Archived: true}}
	var p Publication
	p.Store(&records)
	var writes atomic.Uint64
	at := time.Now().UTC()
	start := p.Load()
	save := func(v any) error {
		release := p.Read()
		if (*p.Load())["one"].ClosedAt != records["one"].ClosedAt || !records["one"].ClosedAt.IsZero() {
			t.Fatal("uncommitted change published")
		}
		release()
		var stored map[string]Record
		raw, err := json.Marshal(v)
		if err != nil || json.Unmarshal(raw, &stored) != nil || len(stored) != 2 || !stored["one"].ClosedAt.Equal(at) {
			t.Fatal("invalid write", err)
		}
		return nil
	}
	fail := closeWriter(func(v any) error { save(v); return context.Canceled })
	if err := p.Close(t.Context(), fail, "setting", records, "one", at, &writes); !errors.Is(err, context.Canceled) || p.Load() != start || writes.Load() != 0 || !records["one"].ClosedAt.IsZero() {
		t.Fatal("failed close changed state")
	}
	a := Applied{Publication: &p, Records: records, Tail: []string{"one", "two"}}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			a.Whole()
			a.Apart()
		}
	})
	if err := p.Close(t.Context(), closeWriter(save), "setting", records, "one", at, &writes); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if p.Load() == start || records["one"].ClosedAt != at || records["one"].wrote != 1 || records["two"].wrote != 0 {
		t.Fatal("missing incremental update")
	}
}

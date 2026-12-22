package spacework

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
)

type fakeNoteReader struct {
	got          []string
	rows         map[string]string
	err          error
	beforeReturn func()
}

func (f *fakeNoteReader) ConversationSpaces(_ context.Context, ids []string) (map[string]string, error) {
	f.got = append(f.got[:0], ids...)
	if f.beforeReturn != nil {
		f.beforeReturn()
	}
	return f.rows, f.err
}

func TestNotesCacheAndMonotonicMerge(t *testing.T) {
	cache := map[string]string{"cached": "", "private": "health"}
	reader := &fakeNoteReader{rows: map[string]string{"missing": "work"}}
	var mu sync.Mutex
	got, err := Notes(context.Background(), []string{"cached", "private", "missing"}, &cache, &mu, reader)
	if err != nil || !reflect.DeepEqual(got, map[string]string{"cached": "", "private": "health", "missing": "work"}) {
		t.Fatalf("Notes = %v, %v", got, err)
	}
	if !reflect.DeepEqual(reader.got, []string{"missing"}) {
		t.Fatalf("store read = %v, want only the cache miss", reader.got)
	}

	cache = map[string]string{}
	reader = &fakeNoteReader{rows: map[string]string{"chat": ""}}
	reader.beforeReturn = func() {
		mu.Lock()
		cache["chat"] = "health"
		mu.Unlock()
	}
	got, err = Notes(context.Background(), []string{"chat"}, &cache, &mu, reader)
	if err != nil || got["chat"] != "health" || cache["chat"] != "health" {
		t.Fatalf("stale empty read replaced a newer non-empty note: got=%v cache=%v err=%v", got, cache, err)
	}
}

func TestNotesReadErrorKeepsCachedHits(t *testing.T) {
	cache := map[string]string{"known": ""}
	reader := &fakeNoteReader{err: errors.New("store unavailable")}
	got, err := Notes(context.Background(), []string{"known", "unknown"}, &cache, &sync.Mutex{}, reader)
	if err == nil || !reflect.DeepEqual(got, map[string]string{"known": ""}) {
		t.Fatalf("Notes error = %v, %v; want cached hit plus error", got, err)
	}
}

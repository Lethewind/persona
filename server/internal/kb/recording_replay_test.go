package kb

import (
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRecordingReplayGuard(t *testing.T) {
	e := goldenEngine(t, nil)
	var changes atomic.Int32
	e.Changed = func(c Change) {
		if c.Kind == KindRecording {
			changes.Add(1)
		}
	}
	e.ObserveChanges()
	now := time.Now().UTC()
	w := extMinutesWrite(recID, now.Add(-time.Hour), "Notes")
	w.Transcript = []RecordingSegment{{End: 1, Text: "Hello"}}
	w.IdempotencyKey = "first"
	put := func(w RecordingWrite) (RecordingWriteResult, error) { return e.PutExtensionRecording(w, "writer", now) }
	first, err := put(w)
	if err != nil || !first.Created || first.Revision != 1 || first.MinutesVersion != 1 || changes.Load() != 3 {
		t.Fatalf("create %+v %v changes=%d", first, err, changes.Load())
	}
	files := map[string]os.FileInfo{}
	for _, name := range []string{"meta.json", "segments.json", "transcript.md", "minutes.json", "minutes.md"} {
		path := e.Store.path(KindRecording, recID, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		files[path] = info
	}
	for _, key := range []string{"first", "", "other"} {
		retry := extMinutesWrite(recID, w.StartedAt.In(time.FixedZone("offset", 3600)), " Notes\n")
		retry.Transcript = w.Transcript
		retry.Title = " Weekly  sync "
		retry.IdempotencyKey = key
		got, err := put(retry)
		if err != nil || !got.Unchanged || got.Created || got.ID != w.ID || got.Revision != 1 || got.MinutesVersion != 1 {
			t.Fatalf("retry %+v %v", got, err)
		}
	}
	w.Minutes.Markdown = "Revised"
	if _, err := put(w); !errors.Is(err, ErrBadRecording) {
		t.Fatalf("key conflict: %v", err)
	}
	for path, old := range files {
		info, err := os.Stat(path)
		if err != nil || !os.SameFile(old, info) || !old.ModTime().Equal(info.ModTime()) {
			t.Fatalf("rewritten %s", path)
		}
	}
	if changes.Load() != 3 {
		t.Fatalf("replay emitted changes: %d", changes.Load())
	}
	w.IdempotencyKey = "second"
	var wg sync.WaitGroup
	var updates atomic.Int32
	for range 12 {
		wg.Go(func() {
			got, err := put(w)
			if err != nil || got.Revision != 2 || got.MinutesVersion != 2 {
				t.Errorf("concurrent write %+v %v", got, err)
			}
			if !got.Unchanged {
				updates.Add(1)
			}
		})
	}
	wg.Wait()
	if updates.Load() != 1 || changes.Load() != 6 {
		t.Fatalf("updates=%d changes=%d", updates.Load(), changes.Load())
	}
}

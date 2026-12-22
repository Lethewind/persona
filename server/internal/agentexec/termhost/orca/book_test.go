package orca

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBookNoteClosedAndPersonaID(t *testing.T) {
	b := OpenBook("")
	now := time.Unix(1_700_000_000, 0)
	provider := "3029711c-1234-5678-90ab-cdef12345678"
	e := b.Note(Entry{Orca: "oc1", Agent: "claude", Provider: provider, Cwd: "/p"}, now)
	if e.Persona != provider {
		t.Fatalf("claude provider id = %q", e.Persona)
	}
	// A second note keeps the assigned persona id.
	e2 := b.Note(Entry{Orca: "oc1", Agent: "codex", Provider: "cx", Title: "T"}, now.Add(time.Minute))
	if e2.Persona != provider || e2.Title != "T" {
		t.Fatalf("second note = %+v", e2)
	}
	open := map[string]bool{}
	taken := map[string]string{}
	closed := b.Closed(open, taken, now.Add(2*time.Hour))
	if len(closed) != 1 || closed[0].Orca != "oc1" {
		t.Fatalf("closed = %+v", closed)
	}
}

func TestPersonaIDPrefersStartedPrefix(t *testing.T) {
	if got := PersonaID("persona-abc123", "codex", ""); got != "abc123" {
		t.Fatalf("started prefix id = %q", got)
	}
	// An Orca id that is not a runtime id and has no usable provider gets the orca- fallback.
	if got := PersonaID("oc/x", "codex", ""); got != "orca-oc/x" {
		t.Fatalf("fallback id = %q", got)
	}
	// A plain runtime-shaped Orca id is used as-is.
	if got := PersonaID("oc-x", "codex", ""); got != "oc-x" {
		t.Fatalf("runtime id = %q", got)
	}
}

func TestEntryChangedIgnoresSeen(t *testing.T) {
	a := Entry{Orca: "o", Seen: 1}
	b := Entry{Orca: "o", Seen: 2}
	if EntryChanged(a, b) {
		t.Fatal("Seen alone is not a change")
	}
	b.Title = "x"
	if !EntryChanged(a, b) {
		t.Fatal("title change must be detected")
	}
}

func TestBookFlushPreservesDirtyAndCleansTempOnWriteFailure(t *testing.T) {
	t.Run("missing parent directory retries on next non-forced flush", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "nested")
		path := filepath.Join(dir, "chats.json")
		b := OpenBook(path)
		now := time.Unix(1_700_000_000, 0)
		b.Note(Entry{Orca: "oc-retry", Agent: "codex", Title: "Retry"}, now)

		// First flush fails because parent directory does not exist yet.
		b.Flush(now, false)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected no file after failed flush, stat err=%v", err)
		}

		// Once the parent directory exists, the very next non-forced flush (even within 5s)
		// must retry and persist the un-flushed state.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		b.Flush(now.Add(time.Second), false)

		reloaded := OpenBook(path)
		got, ok := reloaded.Entry("oc-retry")
		if !ok || got.Title != "Retry" {
			t.Fatalf("entry lost after transient flush failure: got (%+v, %v)", got, ok)
		}
	})

	t.Run("failed rename removes temp file and preserves dirty state", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "chats.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		b := OpenBook(path)
		now := time.Unix(1_700_000_000, 0)
		b.Note(Entry{Orca: "oc-rename", Agent: "codex", Title: "Blocked"}, now)

		// Rename over a directory fails.
		b.Flush(now, true)

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				t.Fatalf("failed rename left orphan temp file %q", e.Name())
			}
		}

		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		b.Flush(now.Add(time.Second), false)

		reloaded := OpenBook(path)
		got, ok := reloaded.Entry("oc-rename")
		if !ok || got.Title != "Blocked" {
			t.Fatalf("entry lost after rename failure: got (%+v, %v)", got, ok)
		}
	})
}

func TestBookFlushConcurrentWritesStayValidAndKeepAllEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chats.json")
	b := OpenBook(path)
	base := time.Unix(1_700_000_000, 0)

	const workers = 8
	const perWorker = 12
	var wg sync.WaitGroup
	stopReader := make(chan struct{})
	readErrCh := make(chan error, 1)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopReader:
				return
			default:
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var decoded []Entry
			if err := json.Unmarshal(raw, &decoded); err != nil {
				select {
				case readErrCh <- fmt.Errorf("observed corrupt chats.json (%q): %w", string(raw), err):
				default:
				}
				return
			}
		}
	}()

	var writers sync.WaitGroup
	for w := range workers {
		writers.Add(1)
		go func(w int) {
			defer writers.Done()
			for i := range perWorker {
				id := fmt.Sprintf("oc-%d-%d", w, i)
				ts := base.Add(time.Duration(w*perWorker+i) * time.Second)
				b.Note(Entry{Orca: id, Agent: "codex", Title: id}, ts)
				b.Flush(ts, true)
			}
		}(w)
	}
	writers.Wait()
	b.Flush(base.Add(time.Hour), true)
	close(stopReader)
	wg.Wait()

	select {
	case err := <-readErrCh:
		t.Fatal(err)
	default:
	}

	reloaded := OpenBook(path)
	for w := range workers {
		for i := range perWorker {
			id := fmt.Sprintf("oc-%d-%d", w, i)
			if got, ok := reloaded.Entry(id); !ok || got.Title != id {
				t.Fatalf("missing entry %q after concurrent flushes: got (%+v, %v)", id, got, ok)
			}
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".tmp") {
			t.Fatalf("leftover temp file %q after concurrent flushes", f.Name())
		}
	}
}

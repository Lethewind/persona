package volcvideo

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/volc-video/internal/ark"
)

func record(id string, state ark.State) Record {
	now := time.Now().UTC()
	return Record{ID: id, Model: ark.DefaultModel, Prompt: "prompt " + id, Duration: 5, State: state, CreatedAt: now, UpdatedAt: now}
}

func TestHistoryKeepsNewestFirstAndPersists(t *testing.T) {
	dir := t.TempDir()
	var h history
	h.load(dir)
	h.add(record("1", ark.StateQueued))
	h.add(record("2", ark.StateRunning))
	if got := h.list(); len(got) != 2 || got[0].ID != "2" || got[1].ID != "1" {
		t.Fatalf("list %+v", got)
	}
	if !h.update("1", func(r *Record) { r.State = ark.StateSucceeded; r.VideoURL = "https://cdn.example/1.mp4" }) {
		t.Fatal("update of a kept task")
	}
	if h.update("nope", func(*Record) {}) {
		t.Fatal("update of an unknown task")
	}
	var h2 history
	h2.load(dir)
	got := h2.list()
	if len(got) != 2 || got[1].ID != "1" || got[1].State != ark.StateSucceeded || got[1].VideoURL != "https://cdn.example/1.mp4" {
		t.Fatalf("reloaded %+v", got)
	}
	info, err := os.Stat(filepath.Join(dir, historyFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("history file mode %o", info.Mode().Perm())
	}
}

func TestHistoryIsCappedAndSkipsBrokenFiles(t *testing.T) {
	dir := t.TempDir()
	var h history
	h.load(dir)
	for i := 0; i < historyMost+10; i++ {
		h.add(record(fmt.Sprintf("task-%d", i), ark.StateQueued))
	}
	if n := len(h.list()); n != historyMost {
		t.Fatalf("kept %d, want %d", n, historyMost)
	}
	if err := os.WriteFile(filepath.Join(dir, historyFile), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var broken history
	broken.load(dir)
	if len(broken.list()) != 0 {
		t.Fatalf("a broken file kept %d tasks", len(broken.list()))
	}
	var nowhere history
	nowhere.load("")
	nowhere.add(record("x", ark.StateQueued)) // no path: in memory only, never a panic
	if len(nowhere.list()) != 1 {
		t.Fatal("an in-memory history lost its task")
	}
}

func TestHistoryUnfinished(t *testing.T) {
	var h history
	h.load("")
	h.add(record("done", ark.StateSucceeded))
	h.add(record("queued", ark.StateQueued))
	h.add(record("running", ark.StateRunning))
	h.add(record("failed", ark.StateFailed))
	got := h.unfinished(1)
	if len(got) != 1 || got[0].ID != "running" {
		t.Fatalf("unfinished %+v", got)
	}
	if got := h.unfinished(10); len(got) != 2 || got[0].ID != "running" || got[1].ID != "queued" {
		t.Fatalf("unfinished %+v", got)
	}
}

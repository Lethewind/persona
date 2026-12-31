package rolepipeline

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestBookAbsentAndColdCacheInvalidation(t *testing.T) {
	var b Book
	now := time.Date(2026, 4, 1, 10, 0, 0, 0, time.UTC)

	// 1. Initial lookup reports all IDs missing and returns writeGen.
	loaded, missing, gen := b.CachedManyWithGen([]string{"cold_none", "cold_pipe", "open_1"})
	if len(loaded) != 0 || len(missing) != 3 {
		t.Fatalf("initial = (%d, %v), want (0, 3)", len(loaded), missing)
	}

	// Populate negative cache + cold pipeline cache with matching gen.
	coldDoc := &assistantwire.RolePipeline{
		TodoID:    "cold_pipe",
		Revision:  1,
		CreatedAt: now,
	}
	b.MarkAbsent(gen, []string{"cold_none"})
	b.SetColdCached(gen, "cold_pipe", coldDoc)

	// 2. Subsequent lookup hits both caches and only reports open_1 missing.
	loaded, missing, gen2 := b.CachedManyWithGen([]string{"cold_none", "cold_pipe", "open_1"})
	if len(loaded) != 1 || loaded["cold_pipe"] == nil || loaded["cold_pipe"].Revision != 1 {
		t.Fatalf("loaded = %+v, want cold_pipe rev 1", loaded)
	}
	if len(missing) != 1 || missing[0] != "open_1" {
		t.Fatalf("missing = %v, want [open_1]", missing)
	}

	// Mutating caller's returned copy must not corrupt cached cold pipeline.
	loaded["cold_pipe"].Revision = 99
	reloaded, _, _ := b.CachedManyWithGen([]string{"cold_pipe"})
	if reloaded["cold_pipe"].Revision != 1 {
		t.Fatalf("cached cold pipeline was mutated to rev %d", reloaded["cold_pipe"].Revision)
	}

	// 3. Local write advances writeGen and invalidates absent/cold entries.
	newDoc := &assistantwire.RolePipeline{
		TodoID:    "cold_none",
		Revision:  2,
		CreatedAt: now.Add(time.Minute),
	}
	b.SetCached("cold_none", newDoc)

	// Stale gen2 must NOT re-mark cold_none absent or overwrite cold_pipe.
	b.MarkAbsent(gen2, []string{"cold_none", "open_1"})
	b.SetColdCached(gen2, "open_1", &assistantwire.RolePipeline{TodoID: "open_1", Revision: 5})

	loaded, missing, _ = b.CachedManyWithGen([]string{"cold_none", "open_1"})
	if loaded["cold_none"] == nil || loaded["cold_none"].Revision != 2 {
		t.Fatalf("SetCached entry lost or overwritten: %+v", loaded["cold_none"])
	}
	if len(missing) != 1 || missing[0] != "open_1" {
		t.Fatalf("stale-gen MarkAbsent/SetColdCached should have been ignored; missing = %v", missing)
	}

	// 4. DropCached clears coldByTodo as well.
	b.DropCached("cold_pipe")
	loaded, missing, _ = b.CachedManyWithGen([]string{"cold_pipe"})
	if len(loaded) != 0 || len(missing) != 1 || missing[0] != "cold_pipe" {
		t.Fatalf("after DropCached(cold_pipe): loaded=%d missing=%v", len(loaded), missing)
	}
}

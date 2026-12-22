package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func coldCorpusEntry(id, text string, status entry.Status, day string) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Interaction, Grain: entry.Action, Text: text, Status: status, Origin: entry.Behavior,
		Count: 1, First: day, Last: day,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-" + id, Day: day, N: 1, Who: entry.WhoSelf,
			Quote: "synthetic quote " + id}},
	}
}

// tieredCorpus writes a state with one hot and two cold entries and opens it again, as a whole-corpus tool does.
func tieredCorpus(t *testing.T) (string, *store.Store) {
	t.Helper()
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-02"
	st.Lock()
	st.S.ActiveDays = []string{"2026-09-01", day}
	for _, e := range []*entry.Entry{
		coldCorpusEntry("hot-a", "Keep answers short", entry.Stable, "2026-11-30"),
		coldCorpusEntry("cold-b", "Deploy on Fridays", entry.Dormant, "2026-09-01"),
		coldCorpusEntry("cold-c", "Verify checksums after a transfer", entry.Dormant, "2026-09-02"),
	} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(day); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	again, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !again.HasColdTier() || len(again.S.Entries) != 1 {
		t.Fatalf("setup: cold tier %v, %d hot entries (want a tier and 1)", again.HasColdTier(), len(again.S.Entries))
	}
	return dir, again
}

// A whole-corpus read sees the cold entries, and a tool that never calls the release writes nothing.
func TestHoldColdCorpusReadsEveryEntryWithoutWriting(t *testing.T) {
	dir, st := tieredCorpus(t)
	before, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holdColdCorpus(st); err != nil {
		t.Fatal(err)
	}
	if len(st.S.Entries) != 3 {
		t.Fatalf("%d entries after holding the cold tier, want 3", len(st.S.Entries))
	}
	after, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("holding the cold tier for a read wrote state.json")
	}
}

// The offline export lists the cold entries too, and re-tiers afterwards: the cold tier is out of memory again and
// the state on disk still holds every entry.
func TestOfflineExportIncludesColdEntries(t *testing.T) {
	dir, st := tieredCorpus(t)
	x, err := export(st, 0)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range x.Entries {
		got[e.ID] = true
	}
	for _, id := range []string{"hot-a", "cold-b", "cold-c"} {
		if !got[id] {
			t.Errorf("export misses %s (%d entries)", id, len(x.Entries))
		}
	}
	for _, e := range x.Entries {
		if len(e.Evidence) != 1 {
			t.Errorf("export entry %s has %d evidence, want 1", e.ID, len(e.Evidence))
		}
	}
	st.Lock()
	loaded, tier := st.ColdLoaded(), st.HasColdTier()
	st.Unlock()
	if loaded || !tier {
		t.Fatalf("after the export: cold loaded %v, tier %v (want unloaded, tiered)", loaded, tier)
	}
	full, err := store.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Entries) != 3 {
		t.Fatalf("%d entries on disk after the export, want 3", len(full.Entries))
	}
}

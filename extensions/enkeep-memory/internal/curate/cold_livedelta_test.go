package curate

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func coldLiveDeltaEntry(text string, status entry.Status, day, ref string) *entry.Entry {
	return &entry.Entry{
		ID: EntryID(entry.Interaction, entry.Action, text, ""), Facet: entry.Interaction, Grain: entry.Action,
		Text: text, Status: status, Origin: entry.Behavior, Count: 1, First: day, Last: day,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: ref, Day: day, N: 2, Who: entry.WhoSelf,
			Quote: "synthetic quote " + ref}},
	}
}

// A LiveDelta drain reaches entries the cold tier holds: a mark_wrong on a cold entry is applied, a fast observation of
// a cold entry's text merges into it (never a hot copy shadowing the cold one), and the commit re-tiers, so the cold
// tier is out of memory again and nothing is lost.
func TestLiveDeltaDrainReachesColdEntries(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	day := "2026-12-02"
	now := time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC)
	stable := coldLiveDeltaEntry("Keep answers short", entry.Stable, "2026-11-30", "chats/persona-a")
	wrong := coldLiveDeltaEntry("Deploy on Fridays", entry.Dormant, "2026-09-01", "chats/persona-b")
	observed := coldLiveDeltaEntry("Verify checksums after a transfer", entry.Dormant, "2026-09-02", "chats/persona-c")
	st.Lock()
	st.S.ActiveDays = []string{"2026-09-01", day}
	for _, e := range []*entry.Entry{stable, wrong, observed} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(day); err != nil {
		t.Fatal(err)
	}
	if st.S.Entries[wrong.ID] != nil || st.S.Entries[observed.ID] != nil || !st.HasColdTier() {
		t.Fatal("the dormant entries did not go cold")
	}
	st.Unlock()

	c := &Curator{St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }, Live: &Live{}}
	if _, err := c.MarkWrongLiveDelta([]string{wrong.ID}, "user", "synthetic reason"); err != nil {
		t.Fatal(err)
	}
	again := coldLiveDeltaEntry(observed.Text, entry.Candidate, day, "chats/persona-d")
	again.Type = "correction"
	if _, _, err := st.LiveDelta().AppendBatch([]store.LiveDeltaEvent{{
		Kind: store.LiveDeltaFastObserve, At: now.Format(time.RFC3339), Day: day, RunID: "fast-cold-1", Entry: again,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatal(err)
	}
	st.Lock()
	loaded := st.ColdLoaded()
	st.Unlock()
	if loaded {
		t.Fatal("the drain's commit left the cold tier in memory")
	}

	full, err := store.Load(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(full.Entries) != 3 {
		t.Fatalf("%d entries after the drain, want 3", len(full.Entries))
	}
	w := full.Entries[wrong.ID]
	if w == nil || len(w.Verdicts) == 0 || w.Verdicts[len(w.Verdicts)-1].Mark != ActWrong {
		t.Fatalf("the cold entry was not marked wrong: %+v", w)
	}
	o := full.Entries[observed.ID]
	if o == nil || len(o.Evidence) < 2 {
		t.Fatalf("the fast observation did not merge into the cold entry: %+v", o)
	}
	refs := map[string]bool{}
	for _, ev := range o.Evidence {
		refs[ev.Ref] = true
	}
	if !refs["chats/persona-c"] || !refs["chats/persona-d"] {
		t.Fatalf("merged evidence refs %v, want the cold entry's and the observation's", refs)
	}
}

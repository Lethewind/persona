package curate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file use clearly fictional garden, bakery, and library scenarios.

func TestCuratorMergePreservesCanonicalScenarioFlagsAndReplayConvergence(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	into := &entry.Entry{
		ID:        "e-garden-into",
		Facet:     entry.Workflow,
		Grain:     entry.Class,
		Type:      "procedure",
		Text:      "Check garden watering timers before evening shift.",
		Situation: "when closing the garden greenhouse",
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		Count:     2,
		First:     "2026-12-01",
		Last:      "2026-12-05",
		Flags:     []string{"keep_me"},
	}
	from := &entry.Entry{
		ID:        "e-garden-from",
		Facet:     entry.Workflow,
		Grain:     entry.Action,
		Type:      "procedure",
		Text:      "Record garden valve pressure before closing.",
		Situation: "when inspecting garden valves",
		Status:    entry.Candidate,
		Origin:    entry.Behavior,
		Count:     1,
		First:     "2026-12-06",
		Last:      "2026-12-06",
		Flags: []string{
			entry.FlagScenarioPrefix + entry.ScenarioVerifyGate,
			entry.FlagScenarioPrefix + entry.ScenarioConfigOps,
			entry.FlagScenarioPrefix + entry.ScenarioReport,
		},
	}
	st.Lock()
	st.S.Entries[into.ID] = into
	st.S.Entries[from.ID] = from
	st.Unlock()

	c := &Curator{St: st}
	// Seed initial EvObserve snapshots where into has not yet received its out-of-band backfill tag.
	c.commit(entry.EvObserve, into, "", "synthetic initial observe", "run-seed")
	c.commit(entry.EvObserve, from, "", "synthetic initial observe", "run-seed")

	// Simulate an out-of-band backfill writing scenario:verify_gate onto live into.Flags without an event.
	st.Lock()
	into.Flags = append(into.Flags, entry.FlagScenarioPrefix+entry.ScenarioVerifyGate)
	st.Unlock()

	if err := c.Merge(from.ID, into.ID, "synthetic duplicate", "run-scenario-merge"); err != nil {
		t.Fatalf("Curator.Merge: %v", err)
	}

	gotTags := entry.EntryScenarioTags(st.S.Entries[into.ID].Flags)
	wantTags := []string{entry.ScenarioVerifyGate, entry.ScenarioConfigOps}
	if !reflect.DeepEqual(gotTags, wantTags) {
		t.Fatalf("merged scenario tags = %v, want %v (capped at %d)", gotTags, wantTags, entry.MaxScenarioTags)
	}
	if !slices.Contains(st.S.Entries[into.ID].Flags, "keep_me") {
		t.Fatalf("non-scenario flag dropped during merge: %v", st.S.Entries[into.ID].Flags)
	}

	// Verify the committed EvMerge patch carries the complete merged canonical scenario flag set
	// and that ReplayEntries converges to the live entry's scenario tags.
	evs, err := st.Events()
	if err != nil {
		t.Fatalf("st.Events: %v", err)
	}
	var foundFullPatch bool
	for _, ev := range evs {
		if ev.Kind == entry.EvMerge && ev.Entry == into.ID {
			var p entry.EventPatch
			if err := json.Unmarshal(ev.Patch, &p); err != nil {
				t.Fatalf("json.Unmarshal patch: %v", err)
			}
			if slices.Contains(p.FlagsAdd, entry.FlagScenarioPrefix+entry.ScenarioVerifyGate) &&
				slices.Contains(p.FlagsAdd, entry.FlagScenarioPrefix+entry.ScenarioConfigOps) {
				foundFullPatch = true
			}
		}
	}
	if !foundFullPatch {
		t.Fatalf("EvMerge patch for %s did not record complete canonical scenario flag set", into.ID)
	}

	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatalf("ReplayEntries: %v", err)
	}
	replayedInto := replayed[into.ID]
	if replayedInto == nil {
		t.Fatalf("replayed entry %s missing", into.ID)
	}
	if got := entry.EntryScenarioTags(replayedInto.Flags); !reflect.DeepEqual(got, wantTags) {
		t.Fatalf("replayed scenario tags = %v, want %v", got, wantTags)
	}
	if !slices.Contains(replayedInto.Flags, "keep_me") {
		t.Fatalf("replayed entry lost non-scenario flag: %v", replayedInto.Flags)
	}
}

func TestCuratorMergeRespectsUserEditedScenarioFlags(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()

	intoTagged := &entry.Entry{
		ID:     "e-garden-user-tagged",
		Facet:  entry.Workflow,
		Grain:  entry.Class,
		Type:   "procedure",
		Text:   "Check garden watering timers before closing.",
		User:   &entry.UserEdit{Text: "Owner curated garden timer rule.", At: "2026-12-05T00:00:00Z"},
		Status: entry.Stable,
		Origin: entry.Behavior,
		Count:  2,
		First:  "2026-12-01",
		Last:   "2026-12-05",
		Flags:  []string{entry.FlagScenarioPrefix + entry.ScenarioVerifyGate},
	}
	from1 := &entry.Entry{
		ID:     "e-garden-from-extra",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "procedure",
		Text:   "Inspect garden valve gauges before closing.",
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Count:  1,
		First:  "2026-12-06",
		Last:   "2026-12-06",
		Flags:  []string{entry.FlagScenarioPrefix + entry.ScenarioConfigOps},
	}
	intoEmpty := &entry.Entry{
		ID:     "e-bakery-user-empty",
		Facet:  entry.Workflow,
		Grain:  entry.Class,
		Type:   "procedure",
		Text:   "Label bakery starter jars after feeding.",
		User:   &entry.UserEdit{Text: "Owner curated bakery starter rule.", At: "2026-12-05T00:00:00Z"},
		Status: entry.Stable,
		Origin: entry.Behavior,
		Count:  2,
		First:  "2026-12-01",
		Last:   "2026-12-05",
	}
	from2 := &entry.Entry{
		ID:     "e-bakery-from-tag",
		Facet:  entry.Workflow,
		Grain:  entry.Action,
		Type:   "procedure",
		Text:   "Write feed time on sourdough jar lid.",
		Status: entry.Candidate,
		Origin: entry.Behavior,
		Count:  1,
		First:  "2026-12-06",
		Last:   "2026-12-06",
		Flags:  []string{entry.FlagScenarioPrefix + entry.ScenarioDocFormat},
	}

	st.Lock()
	st.S.Entries[intoTagged.ID] = intoTagged
	st.S.Entries[from1.ID] = from1
	st.S.Entries[intoEmpty.ID] = intoEmpty
	st.S.Entries[from2.ID] = from2
	st.Unlock()

	c := &Curator{St: st}
	c.commit(entry.EvObserve, intoTagged, "", "seed", "run-seed")
	c.commit(entry.EvObserve, from1, "", "seed", "run-seed")
	c.commit(entry.EvObserve, intoEmpty, "", "seed", "run-seed")
	c.commit(entry.EvObserve, from2, "", "seed", "run-seed")

	if err := c.Merge(from1.ID, intoTagged.ID, "synthetic user-edited tagged", "run-user-merge"); err != nil {
		t.Fatalf("Merge into user-edited tagged entry: %v", err)
	}
	if err := c.Merge(from2.ID, intoEmpty.ID, "synthetic user-edited empty", "run-user-merge"); err != nil {
		t.Fatalf("Merge into user-edited empty entry: %v", err)
	}

	if got := entry.EntryScenarioTags(st.S.Entries[intoTagged.ID].Flags); !reflect.DeepEqual(got, []string{entry.ScenarioVerifyGate}) {
		t.Fatalf("user-edited entry with existing scenario tag changed to %v, want [%s]", got, entry.ScenarioVerifyGate)
	}
	if got := entry.EntryScenarioTags(st.S.Entries[intoEmpty.ID].Flags); !reflect.DeepEqual(got, []string{entry.ScenarioDocFormat}) {
		t.Fatalf("user-edited entry with empty scenario tags = %v, want [%s]", got, entry.ScenarioDocFormat)
	}

	evs, err := st.Events()
	if err != nil {
		t.Fatalf("st.Events: %v", err)
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatalf("ReplayEntries: %v", err)
	}
	if got := entry.EntryScenarioTags(replayed[intoTagged.ID].Flags); !reflect.DeepEqual(got, []string{entry.ScenarioVerifyGate}) {
		t.Fatalf("replayed user-edited tagged entry = %v, want [%s]", got, entry.ScenarioVerifyGate)
	}
	if got := entry.EntryScenarioTags(replayed[intoEmpty.ID].Flags); !reflect.DeepEqual(got, []string{entry.ScenarioDocFormat}) {
		t.Fatalf("replayed user-edited empty entry = %v, want [%s]", got, entry.ScenarioDocFormat)
	}
}

func TestLegacyStateJSONWithoutScenarioFlagsLoadsAndMergesCleanly(t *testing.T) {
	dir := t.TempDir()
	legacyState := map[string]any{
		"version": store.Version,
		"entries": map[string]any{
			"e-bakery-legacy": map[string]any{
				"id":     "e-bakery-legacy",
				"facet":  "workflow",
				"grain":  "class",
				"type":   "procedure",
				"text":   "Preheat bakery hearth stones thirty minutes before baking.",
				"status": "stable",
				"origin": "behavior",
				"count":  2,
				"first":  "2026-11-01",
				"last":   "2026-11-10",
			},
			"e-bakery-tagged": map[string]any{
				"id":     "e-bakery-tagged",
				"facet":  "workflow",
				"grain":  "action",
				"type":   "procedure",
				"text":   "Verify bakery oven thermometer before loading loaves.",
				"status": "candidate",
				"origin": "behavior",
				"count":  1,
				"first":  "2026-12-01",
				"last":   "2026-12-01",
				"flags":  []string{entry.FlagScenarioPrefix + entry.ScenarioVerifyGate},
			},
		},
	}
	raw, err := json.Marshal(legacyState)
	if err != nil {
		t.Fatalf("marshal legacy state: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "state.json"), raw, 0o600); err != nil {
		t.Fatalf("write legacy state.json: %v", err)
	}

	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open legacy state: %v", err)
	}
	defer st.Close()

	if tags := entry.EntryScenarioTags(st.S.Entries["e-bakery-legacy"].Flags); len(tags) != 0 {
		t.Fatalf("legacy entry unexpectedly had scenario tags: %v", tags)
	}
	c := &Curator{St: st}
	if err := c.Merge("e-bakery-tagged", "e-bakery-legacy", "synthetic legacy merge", "run-legacy-merge"); err != nil {
		t.Fatalf("merge into legacy entry failed: %v", err)
	}
	if got := entry.EntryScenarioTags(st.S.Entries["e-bakery-legacy"].Flags); !reflect.DeepEqual(got, []string{entry.ScenarioVerifyGate}) {
		t.Fatalf("legacy entry scenario tags after merge = %v, want [%s]", got, entry.ScenarioVerifyGate)
	}
}

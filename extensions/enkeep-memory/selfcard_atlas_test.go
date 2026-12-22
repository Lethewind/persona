package main

// End-to-end tests for the self-card and atlas consumption package:
//   - the exit-gate CLI compiles the full state -> self-card surface and passes on
//     synthetic fixtures, and returns the sentinel failure error
//     (non-zero exit in main) when a hard check fails;
//   - selfcard_atlas=false keeps the memory.entries surface free of self-card and atlas rows
//     (zero behavior change);
//   - selfcard_atlas=true emits the frozen surface, reuses it across same-day
//     minor state changes (publish count stays 1), and breaks the freeze on a
//     C1 correction event with the new value reaching the self card;
//   - the config resolver and the embedded manifest declare the switch default
//     off with the documented environment override.
//
// All fixtures are synthetic English placeholder data; no actual names, hosts or
// paths appear.

import (
	"encoding/json"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// selfCardCLIStateDir writes a synthetic two-slot core state into a fresh temp state
// directory and returns it. When withQual is false the slot entries carry no
// caliber qualifier, which makes exit-gate check 4 (selfcard_labels) fail.
func selfCardCLIStateDir(t *testing.T, withQual bool) string {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	qual := "synthetic self-reported caliber"
	if !withQual {
		qual = ""
	}
	st.S.Entries = map[string]*entry.Entry{
		"e-name": {
			ID: "e-name", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
			Text: "My name is Theta Fixturely", Target: "Theta Fixturely", Qual: qual,
			Flags: []string{"slot:identity.name"},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: "chat", Ref: "r-name", Day: "2026-11-02",
				Ch: entry.ChannelTyped,
			}},
		},
		"e-birth": {
			ID: "e-birth", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
			Text: "I was born in the year 1901", Target: "1901", Qual: "stated birth year anchor",
			Flags: []string{"slot:bio.birth_year"},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: "chat", Ref: "r-birth", Day: "2026-11-02",
				Ch: entry.ChannelConfirm,
			}},
		},
	}
	if err := st.Save(); err != nil {
		t.Fatalf("store.Save: %v", err)
	}
	return dir
}

func selfCardCheckByName(rep *memsrc.ExitGateReport, id string) *memsrc.GateCheck {
	for i := range rep.Checks {
		if rep.Checks[i].ID == id {
			return &rep.Checks[i]
		}
	}
	return nil
}

func TestExitGateCLIHappyPath(t *testing.T) {
	dir := selfCardCLIStateDir(t, true)
	rep, err := runExitGateWithClaims(dir, "", "en", "2026-12-05")
	if err != nil {
		t.Fatalf("runExitGate: %v", err)
	}
	if !rep.Pass {
		for _, c := range rep.Checks {
			if !c.Pass {
				t.Errorf("check %s failed: %s %v", c.ID, c.Message, c.Failures)
			}
		}
		t.Fatalf("gate report should pass on the clean synthetic fixture: %+v", rep)
	}
	if rep.SelfCardLineCount < 2 || rep.SelfCardLabelMissing != 0 {
		t.Fatalf("self-card metrics wrong: lines=%d missing=%d", rep.SelfCardLineCount, rep.SelfCardLabelMissing)
	}
	if rep.MapSlotValueLeaks != 0 {
		t.Fatalf("atlas leaks = %d, want 0", rep.MapSlotValueLeaks)
	}
	for _, id := range []string{"resident_bytes", "resident_rules", "atlas_slot_leaks", "selfcard_labels"} {
		c := selfCardCheckByName(rep, id)
		if c == nil || !c.Pass {
			t.Errorf("required check %s missing or failing: %+v", id, c)
		}
	}

	// The CLI entry point prints the JSON report and returns nil on pass.
	if err := exitGateCmd([]string{"-state", dir, "-lang", "en", "-today", "2026-12-05"}); err != nil {
		t.Fatalf("exitGateCmd happy path: %v", err)
	}
	// A direct state.json file path is accepted as well.
	if _, err := runExitGateWithClaims(filepath.Join(dir, "state.json"), "", "en", "2026-12-05"); err != nil {
		t.Fatalf("runExitGate on state.json file: %v", err)
	}
}

// TestExitGateCLIEmptyQualGetsFallback verifies the caliber fallback:
// a legacy slot entry without an explicit Qual no longer fails the gate
// through the pipeline — BuildSelfCard fills the deterministic "current"
// caliber (English surface), and the rendered line keeps the source label.
// The gate's hard rejection of a hand-built deficient line is covered in the
// memsrc package TestExitGateFailureChecks.
func TestExitGateCLIEmptyQualGetsFallback(t *testing.T) {
	dir := selfCardCLIStateDir(t, false)
	rep, err := runExitGateWithClaims(dir, "", "en", "2026-12-05")
	if err != nil {
		t.Fatalf("runExitGate: %v", err)
	}
	if !rep.Pass {
		for _, c := range rep.Checks {
			if !c.Pass {
				t.Errorf("check %s failed: %s %v", c.ID, c.Message, c.Failures)
			}
		}
		t.Fatalf("empty-qual legacy fixture should be healed by the qual fallback, report=%+v", rep)
	}
	c := selfCardCheckByName(rep, "selfcard_labels")
	if c == nil || !c.Pass || c.Actual != 0 {
		t.Fatalf("selfcard_labels check should pass after fallback: %+v", c)
	}

	// The CLI command prints the report and returns nil on a passing gate.
	if err := exitGateCmd([]string{"-state", dir, "-lang", "en", "-today", "2026-12-05"}); err != nil {
		t.Fatalf("exitGateCmd on healed fixture: %v", err)
	}
}

// TestExitGateCmdMissingStateErrors verifies the CLI's error/non-zero path for
// an unreadable state (main maps any returned error to exit code 1).
func TestExitGateCmdMissingStateErrors(t *testing.T) {
	if err := exitGateCmd([]string{"-state", t.TempDir(), "-lang", "en"}); err == nil {
		t.Fatal("exitGateCmd on a directory without state.json must fail")
	}
	if err := exitGateCmd(nil); err == nil {
		t.Fatal("exitGateCmd without -state must fail")
	}
}

func TestSelfcardAtlasConfigResolverAndManifest(t *testing.T) {
	c := curate.Defaults()
	if c.SelfcardAtlas {
		t.Fatal("curate.Defaults must set selfcard_atlas=false")
	}
	if c.SelfcardAtlasOn() {
		t.Fatal("default resolver must be off")
	}
	t.Setenv(curate.SelfcardAtlasEnv, "true")
	if !c.SelfcardAtlasOn() {
		t.Fatal("ENKEEP_SELFCARD_ATLAS=true must enable")
	}
	t.Setenv(curate.SelfcardAtlasEnv, "0")
	c.SelfcardAtlas = true
	if c.SelfcardAtlasOn() {
		t.Fatal("env 0 must override a true saved setting")
	}
	t.Setenv(curate.SelfcardAtlasEnv, "unrecognized")
	if !c.SelfcardAtlasOn() {
		t.Fatal("unrecognized env value must be ignored and fall back to the saved setting")
	}

	// The embedded source manifest declares the boolean switch with default false.
	var authorMap map[string]any
	if err := json.Unmarshal(authorManifest, &authorMap); err != nil {
		t.Fatal(err)
	}
	cfg, ok := authorMap["configuration"].(map[string]any)
	if !ok {
		t.Fatal("authorManifest missing configuration object")
	}
	props, ok := cfg["properties"].(map[string]any)
	if !ok {
		t.Fatal("configuration missing properties")
	}
	sc, ok := props["selfcard_atlas"].(map[string]any)
	if !ok {
		t.Fatal("manifest configuration.properties.selfcard_atlas missing")
	}
	if sc["type"] != "boolean" || sc["default"] != false {
		t.Fatalf("selfcard_atlas manifest declaration wrong: %+v", sc)
	}
}

// selfCardMemoryPage calls the app's memory.entries handler and returns the result.
func selfCardMemoryPage(t *testing.T, a *app) memsrc.Result {
	t.Helper()
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	out, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": memorySourceID, "limit": 500}))
	if err != nil {
		t.Fatalf("memory.entries: %v", err)
	}
	r, ok := out.(memsrc.Result)
	if !ok {
		t.Fatalf("memory.entries result type %T", out)
	}
	return r
}

func selfCardEntryTexts(r memsrc.Result) map[string]string {
	out := map[string]string{}
	for _, e := range r.Entries {
		if strings.HasPrefix(e.ID, "w2:") {
			out[e.ID] = e.Text
		}
	}
	return out
}

func TestSelfcardAtlasOffHasNoSelfCardSurface(t *testing.T) {
	t.Setenv(curate.SelfcardAtlasEnv, "")
	a, st := toolApp(t)
	if a.selfcardAtlasEnabled() {
		t.Fatal("selfcard_atlas must default to off in the test app")
	}
	st.S.Entries = map[string]*entry.Entry{
		"i-a": {ID: "i-a", Facet: entry.Interaction, Grain: entry.Class, Text: "water the seedlings first",
			Status: entry.Stable, Count: 2, Origin: entry.Behavior,
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting}},
	}
	a.c.Live = &curate.Live{}
	a.c.Publish()
	r := selfCardMemoryPage(t, a)
	for _, e := range r.Entries {
		if strings.HasPrefix(e.ID, "w2:") {
			t.Fatalf("self-card surface row %s served while selfcard_atlas is off", e.ID)
		}
	}
}

func TestSelfcardAtlasOnFreezeReuseAndCorrectionBreak(t *testing.T) {
	t.Setenv(curate.SelfcardAtlasEnv, "")
	a, st := toolApp(t)
	st.S.Entries = map[string]*entry.Entry{
		"e-name": {
			ID: "e-name", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
			Text: "My name is Theta Fixturely", Target: "Theta Fixturely", Qual: "synthetic caliber",
			Flags: []string{"slot:identity.name"},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: "chat", Ref: "r-name", Day: "2026-11-02",
				Ch: entry.ChannelTyped,
			}},
		},
		"e-birth": {
			ID: "e-birth", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
			Text: "I was born in 1901", Target: "1901", Qual: "stated birth year anchor",
			Flags: []string{"slot:bio.birth_year"},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: "chat", Ref: "r-birth", Day: "2026-11-02",
				Ch: entry.ChannelConfirm,
			}},
		},
	}
	a.c.Live = &curate.Live{}
	a.c.Publish()

	// Switch on and read: the self-card surface is published and persisted.
	a.c.UpdateConfig(func(cf *curate.Config) {
		cf.SelfcardAtlas = true
	})
	r1 := selfCardMemoryPage(t, a)
	surfaceRowsFirst := selfCardEntryTexts(r1)
	nameLine, ok := surfaceRowsFirst["w2:selfcard:identity.name"]
	if !ok || !strings.Contains(nameLine, "Theta Fixturely") {
		t.Fatalf("first self-card surface page missing projected name line: %v", surfaceRowsFirst)
	}
	if !strings.Contains(surfaceRowsFirst["w2:selfcard:bio.birth_year"], "1901") {
		t.Fatalf("birth anchor line missing: %q", surfaceRowsFirst["w2:selfcard:bio.birth_year"])
	}
	ledger, err := memsrc.LoadFreezeLedger(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.PublishCount != 1 || ledger.FrozenDay != a.serviceAsOfDay() {
		t.Fatalf("initial freeze ledger wrong: %+v (day=%s)", ledger, a.serviceAsOfDay())
	}

	// A minor non-core entry fluctuates the state; the same-day freeze must
	// reuse the exact frozen self-card surface entries and not increment the publish count.
	st.S.Entries["i-minor"] = &entry.Entry{
		ID: "i-minor", Facet: entry.Interaction, Text: "prefer rinsing each jar with hot water",
		Status: entry.Stable, Count: 2, Origin: entry.Behavior,
	}
	a.c.Publish()
	r2 := selfCardMemoryPage(t, a)
	surfaceRowsSecond := selfCardEntryTexts(r2)
	if len(surfaceRowsSecond) != len(surfaceRowsFirst) {
		t.Fatalf("frozen self-card surface row count changed: %d -> %d", len(surfaceRowsFirst), len(surfaceRowsSecond))
	}
	for id, text := range surfaceRowsFirst {
		if surfaceRowsSecond[id] != text {
			t.Fatalf("frozen entry %s changed on same-day minor fluctuation:\nfirst=%q\nsecond=%q", id, text, surfaceRowsSecond[id])
		}
	}
	ledger2, err := memsrc.LoadFreezeLedger(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger2.PublishCount != 1 {
		t.Fatalf("same-day reuse must not republish, count=%d", ledger2.PublishCount)
	}

	// A C1 correction event on the name slot breaks the freeze immediately and
	// the re-settled self card carries the new value. toolApp fixes the curator
	// clock at 2026-11-09 UTC, so serviceAsOfDay is 2026-11-08; the correction
	// must be dated on/before that as-of day or the time-slice filter treats it
	// as a future claim.
	ev := settle.CorrectionEvent{
		ID:       "ct-w2-test-1",
		At:       "2026-11-05T12:00:00Z",
		Type:     settle.CorrectionCorrect,
		Slot:     "self|identity.name",
		ValueFP:  settle.Fingerprint("self|identity.name", "Theta Fixturely"),
		NewValue: "Theta Fixturely-Stubbe",
		Ref:      settle.CorrectionRef{Source: "chat", Ref: "r-corr", Day: "2026-11-05"},
		By:       settle.CorrectionByUser,
	}
	if _, err := store.AppendCorrectionEvents(st.Dir, []settle.CorrectionEvent{ev}); err != nil {
		t.Fatalf("append correction: %v", err)
	}
	r3 := selfCardMemoryPage(t, a)
	surfaceRowsThird := selfCardEntryTexts(r3)
	nameLine3 := surfaceRowsThird["w2:selfcard:identity.name"]
	if !strings.Contains(nameLine3, "Theta Fixturely-Stubbe") {
		day := a.serviceAsOfDay()
		for _, in := range selfCardSlotInputsFromStateWithSharedClaims(st.S, st.Dir, day, sharedClaimsInput{Mode: curate.ClaimsReadOff}, nil) {
			if in.Spec.Slot == "identity.name" {
				t.Logf("identity.name decision: current=%+v dropped=%+v disputed=%+v",
					in.Decision.Current, in.Decision.Dropped, in.Decision.Disputed)
			}
		}
		ids := make([]string, 0, len(surfaceRowsThird))
		for id := range surfaceRowsThird {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		t.Logf("self-card ids (%d): %v; freeze day=%q corrSeq=%d", len(ids), ids, day, selfCardCoreCorrectionSeq(st.Dir))
		t.Fatalf("C1 correction did not reach the self card after freeze break: %q", nameLine3)
	}
	if strings.Contains(nameLine3, "Theta Fixturely (") {
		t.Fatalf("old name value still rendered as the slot value: %q", nameLine3)
	}
	ledger3, err := memsrc.LoadFreezeLedger(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger3.PublishCount != 2 || ledger3.LastReason != memsrc.FreezeReasonCoreCorrection {
		t.Fatalf("correction break ledger wrong: count=%d reason=%q", ledger3.PublishCount, ledger3.LastReason)
	}
}

// TestSelfCardSlotProjectionCorrectionReplay isolates the adapter -> pure settler ->
// self-card projection chain with a C1 correct event: the old value is
// tombstoned by its fingerprint and the event's new value becomes the confirmed
// current projected onto the self card.
func TestSelfCardSlotProjectionCorrectionReplay(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries = map[string]*entry.Entry{
		"e-name": {
			ID: "e-name", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
			Text: "My name is Theta Fixturely", Target: "Theta Fixturely", Qual: "synthetic caliber",
			Flags: []string{"slot:identity.name"},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: "chat", Ref: "r-name", Day: "2026-11-02",
				Ch: entry.ChannelTyped,
			}},
		},
	}
	ev := settle.CorrectionEvent{
		ID:       "ct-w2-isolated-1",
		At:       "2026-12-05T12:00:00Z",
		Type:     settle.CorrectionCorrect,
		Slot:     "self|identity.name",
		ValueFP:  settle.Fingerprint("self|identity.name", "Theta Fixturely"),
		NewValue: "Theta Fixturely-Stubbe",
		Ref:      settle.CorrectionRef{Source: "chat", Ref: "r-corr", Day: "2026-12-04"},
		By:       settle.CorrectionByUser,
	}
	if _, err := store.AppendCorrectionEvents(dir, []settle.CorrectionEvent{ev}); err != nil {
		t.Fatal(err)
	}

	inputs := selfCardSlotInputsFromStateWithSharedClaims(st.S, dir, "2026-12-05", sharedClaimsInput{Mode: curate.ClaimsReadOff}, nil)
	var nameIn memsrc.SelfCardSlotInput
	found := false
	for _, in := range inputs {
		if in.Spec.Slot == "identity.name" {
			nameIn = in
			found = true
		}
	}
	if !found {
		t.Fatal("identity.name input missing from the core slot projection")
	}
	if len(nameIn.Decision.Current) != 1 {
		t.Fatalf("expected exactly one current after correction, got %+v (dropped=%+v)",
			nameIn.Decision.Current, nameIn.Decision.Dropped)
	}
	if got := nameIn.Decision.Current[0].Value; got != "Theta Fixturely-Stubbe" {
		t.Fatalf("corrected current value = %q, want Theta Fixturely-Stubbe", got)
	}
	if !nameIn.Decision.Current[0].Confirmed {
		t.Fatal("C1 correction current must be confirmed")
	}
	card := memsrc.BuildSelfCard(inputs, "en")
	var line string
	for _, l := range card.Lines {
		if l.Slot == "identity.name" {
			line = l.Text
		}
	}
	if !strings.Contains(line, "Theta Fixturely-Stubbe") {
		t.Fatalf("self-card line missing corrected value: %q (dropped=%v)", line, card.DroppedSlots)
	}
}

// TestBuildSelfCardAtlasProjectTaskCounts is a regression test: task nodes
// without an explicit project attribute must not be counted into every project,
// and tasks attributed to another project must not leak across rows.
func TestBuildSelfCardAtlasProjectTaskCounts(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Exits = &entry.Exits{Projects: []entry.KBProject{
		{ID: "p-atlas", Name: "Synth Project A"},
		{ID: "p-other", Name: "Other Project"},
	}}
	st.S.Graph = &store.Graph{Nodes: map[string]*store.Node{
		"t-atlas-done":   {ID: "t-atlas-done", Type: "task", Name: "atlas done", Status: "active", Attrs: map[string]string{"project": "Synth Project A", "status": "done"}},
		"t-atlas-open":   {ID: "t-atlas-open", Type: "task", Name: "atlas open", Status: "active", Attrs: map[string]string{"project": "Synth Project A", "status": "open"}},
		"t-unattributed": {ID: "t-unattributed", Type: "task", Name: "no project attr", Status: "active", Attrs: map[string]string{}},
		"t-other-open":   {ID: "t-other-open", Type: "task", Name: "other open", Status: "active", Attrs: map[string]string{"project": "Other Project", "status": "open"}},
		"t-merged":       {ID: "t-merged", Type: "task", Name: "merged", Status: "active", MergedInto: "n-1", Attrs: map[string]string{"project": "Synth Project A", "status": "open"}},
	}}

	in := buildSelfCardAtlasInput(st.S, nil, nil, "en")
	counts := map[string]memsrc.AtlasProjectRow{}
	for _, p := range in.Projects {
		counts[p.Name] = p
	}
	atlas, ok := counts["Synth Project A"]
	if !ok {
		t.Fatalf("Synth Project A project row missing: %+v", in.Projects)
	}
	if atlas.Active != 1 || atlas.Archived != 1 {
		t.Fatalf("Synth Project A counts = active %d archived %d, want 1/1 (unattributed/other/merged excluded)", atlas.Active, atlas.Archived)
	}
	other, ok := counts["Other Project"]
	if !ok {
		t.Fatalf("Other Project row missing: %+v", in.Projects)
	}
	if other.Active != 1 || other.Archived != 0 {
		t.Fatalf("Other Project counts = active %d archived %d, want 1/0", other.Active, other.Archived)
	}
}

// TestSelfCardFreezeConcurrentPagesSinglePublish is a regression test:
// concurrent memory.entries-style self-card surface builds must serialize on the freeze lock,
// share one cached surface and persist the freeze ledger exactly once.
func TestSelfCardFreezeConcurrentPagesSinglePublish(t *testing.T) {
	t.Setenv(curate.SelfcardAtlasEnv, "")
	a, st := toolApp(t)
	st.S.Entries = map[string]*entry.Entry{
		"e-name": {
			ID: "e-name", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
			Text: "My name is Theta Fixturely", Target: "Theta Fixturely", Qual: "synthetic caliber",
			Flags: []string{"slot:identity.name"},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: "chat", Ref: "r-name", Day: "2026-11-02",
				Ch: entry.ChannelTyped,
			}},
		},
	}
	a.c.Live = &curate.Live{}
	a.c.Publish()
	day := a.serviceAsOfDay()

	const n = 8
	var wg sync.WaitGroup
	surfaces := make([]*memsrc.SelfCardSurface, n)
	errs := make([]error, n)
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			surfaces[i], errs[i] = a.frozenSelfCardSurface(st.S, day, nil)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent frozen self-card surface %d: %v", i, err)
		}
		if surfaces[i] == nil {
			t.Fatalf("concurrent call %d returned nil surface", i)
		}
	}
	firstIDs := selfCardEntryIDs(surfaces[0])
	for i := 1; i < n; i++ {
		if got := selfCardEntryIDs(surfaces[i]); strings.Join(got, ",") != strings.Join(firstIDs, ",") {
			t.Fatalf("concurrent surface %d ids differ: %v vs %v", i, got, firstIDs)
		}
	}
	ledger, err := memsrc.LoadFreezeLedger(st.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if ledger.PublishCount != 1 {
		t.Fatalf("concurrent builds must publish exactly once, got count=%d", ledger.PublishCount)
	}
}

// TestSelfCardFreezeSameDayLowChannelFluctuationKeepsSnapshot is a regression
// test: an intraday C2 typed fill of a previously empty core slot does
// not advance the correction sequence or move the C0/C1 signature; even after
// a cache invalidation forces a rebuild, the durable same-day freeze is reused
// and the new low-channel value is not served.
func TestSelfCardFreezeSameDayLowChannelFluctuationKeepsSnapshot(t *testing.T) {
	t.Setenv(curate.SelfcardAtlasEnv, "")
	a, st := toolApp(t)
	st.S.Entries = map[string]*entry.Entry{
		"e-birth": {
			ID: "e-birth", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
			Text: "I was born in 1901", Target: "1901", Qual: "stated birth year anchor",
			Flags: []string{"slot:bio.birth_year"},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: "chat", Ref: "r-birth", Day: "2026-11-02",
				Ch: entry.ChannelConfirm,
			}},
		},
	}
	a.c.Live = &curate.Live{}
	a.c.Publish()
	day := a.serviceAsOfDay()

	first, err := a.frozenSelfCardSurface(st.S, day, nil)
	if err != nil {
		t.Fatal(err)
	}
	if selfCardSurfaceHasValue(first, "Synthville") {
		t.Fatal("initial surface must not contain the later city value")
	}
	ledger1, _ := memsrc.LoadFreezeLedger(st.Dir)
	if ledger1.PublishCount != 1 {
		t.Fatalf("initial publish count=%d want 1", ledger1.PublishCount)
	}

	// A same-day ordinary C2 typed statement fills an empty core slot. This is
	// not a C0/C1 correction and writes no corrections.jsonl event.
	st.S.Entries["e-city"] = &entry.Entry{
		ID: "e-city", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
		Text: "I live in Synthville", Target: "Synthville", Qual: "typed self report",
		Flags: []string{"slot:loc.city"},
		Evidence: []entry.Evidence{{
			Who: entry.WhoSelf, Role: "user", Source: "chat", Ref: "r-city", Day: "2026-11-05",
			Ch: entry.ChannelTyped,
		}},
	}
	a.c.Publish()
	// Simulate a write-path cache invalidation (marks/page actions/live delta
	// all call invalidateMemoryCaches): the process cache is dropped, so the
	// next read rebuilds and must still honor the durable same-day freeze.
	a.invalidateMemoryCaches()

	second, err := a.frozenSelfCardSurface(st.S, day, nil)
	if err != nil {
		t.Fatal(err)
	}
	if selfCardSurfaceHasValue(second, "Synthville") {
		t.Fatal("a same-day C2-only fluctuation must not break the frozen snapshot")
	}
	ledger2, _ := memsrc.LoadFreezeLedger(st.Dir)
	if ledger2.PublishCount != 1 {
		t.Fatalf("C2-only intraday change must not republish, count=%d", ledger2.PublishCount)
	}
}

func selfCardEntryIDs(s *memsrc.SelfCardSurface) []string {
	ids := make([]string, 0, len(s.Entries))
	for _, e := range s.Entries {
		ids = append(ids, e.ID)
	}
	sort.Strings(ids)
	return ids
}

func selfCardSurfaceHasValue(s *memsrc.SelfCardSurface, value string) bool {
	for _, e := range s.Entries {
		if strings.Contains(e.Text, value) {
			return true
		}
	}
	return false
}

// TestSelfCardStandingExcludesAllHistoryEmptyStableSlot verifies end-to-end
// from store.State through selfCardSlotInputsFromStateWithSharedClaims and
// CompileSelfCardSurface that an empty StabilityStable core slot populated only
// by an all-history Candidate entry never enters the standing self card, while
// a live entry on the same slot projects normally.
func TestSelfCardStandingExcludesAllHistoryEmptyStableSlot(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.S.Entries = map[string]*entry.Entry{
		"e-live-name": {
			ID: "e-live-name", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
			Text: "My name is Theta Fixturely", Target: "Theta Fixturely", Qual: "stated",
			Flags: []string{"slot:identity.name"},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: entry.SrcChat, Ref: "chats/live-name", Day: "2026-11-02",
				Ch: entry.ChannelTyped,
			}},
		},
		"h3-synth-hometown": {
			ID: "h3-synth-hometown", Facet: entry.Persona, Status: entry.Candidate, Kind: entry.KindState,
			Origin: entry.Behavior,
			Text:   "My hometown is Synth Archive Town", Target: "Synth Archive Town",
			Flags: []string{"slot:bio.hometown"},
			Vt:    &entry.ValidTime{F: "2019-05", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
			Evidence: []entry.Evidence{{
				Who: entry.WhoSelf, Role: "user", Source: entry.SrcChat, Ref: "chats/hist-hometown", Day: "2019-05-01",
				Era: entry.EraHistory,
			}},
		},
	}

	inputs := selfCardSlotInputsFromStateWithSharedClaims(st.S, dir, "2026-12-15", sharedClaimsInput{Mode: curate.ClaimsReadOff}, nil)
	surf := memsrc.CompileSelfCardSurface(memsrc.SurfaceCompileInput{
		AsOfDay:    "2026-12-15",
		Lang:       "zh-Hans",
		SlotInputs: inputs,
	})
	if len(surf.SelfCard.Lines) != 1 || surf.SelfCard.Lines[0].Slot != "identity.name" {
		t.Fatalf("all-history empty stable slot must not reach self card: %+v", surf.SelfCard.Lines)
	}
	if selfCardSurfaceHasValue(surf, "Synth Archive Town") {
		t.Fatalf("all-history hometown value leaked into standing surface: %+v", surf.Entries)
	}
	for _, e := range surf.Entries {
		if e.ID == "w2:selfcard:bio.hometown" {
			t.Fatalf("unexpected standing selfcard entry for history-only slot: %+v", e)
		}
	}

	// Adding a live entry for bio.hometown projects it normally.
	st.S.Entries["e-live-hometown"] = &entry.Entry{
		ID: "e-live-hometown", Facet: entry.Persona, Status: entry.Stable, Kind: entry.KindState,
		Text: "My hometown is Synth Live Town", Target: "Synth Live Town", Qual: "stated",
		Flags: []string{"slot:bio.hometown"},
		Evidence: []entry.Evidence{{
			Who: entry.WhoSelf, Role: "user", Source: entry.SrcChat, Ref: "chats/live-hometown", Day: "2026-11-10",
			Ch: entry.ChannelTyped,
		}},
	}
	inputs2 := selfCardSlotInputsFromStateWithSharedClaims(st.S, dir, "2026-12-15", sharedClaimsInput{Mode: curate.ClaimsReadOff}, nil)
	surf2 := memsrc.CompileSelfCardSurface(memsrc.SurfaceCompileInput{
		AsOfDay:    "2026-12-15",
		Lang:       "en",
		SlotInputs: inputs2,
	})
	if len(surf2.SelfCard.Lines) != 2 || !selfCardSurfaceHasValue(surf2, "Synth Live Town") {
		t.Fatalf("live bio.hometown must project normally: %+v", surf2.SelfCard.Lines)
	}
}

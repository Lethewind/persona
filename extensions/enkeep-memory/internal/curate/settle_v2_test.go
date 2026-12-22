package curate

// settle_v2 wiring tests: the three-state switch, the entry->settle bridge and
// slot inference, shadow read-only comparison, on-mode application with
// transition-seed retirement, tombstone replay, the fact fast-cue expansion,
// and fast correction-event derivation. All fixtures are synthetic and
// offline; no model calls except the stub fast-path trigger test.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

func wp14Run() *store.Run {
	return &store.Run{ID: "suite-a-test-run", Kind: "daily", Period: "2026-12-05", Counts: map[string]int{}}
}

func wp14Evidence(source, ref, day string, n int, who, role string, extra func(*entry.Evidence)) entry.Evidence {
	ev := entry.Evidence{Source: source, Ref: ref, Day: day, N: n, Who: who, Role: role}
	if extra != nil {
		extra(&ev)
	}
	return ev
}

func wp14LevelEntry(id, value string, status entry.Status, kind entry.EntryKind, evs ...entry.Evidence) *entry.Entry {
	return &entry.Entry{
		ID: id, Facet: entry.Persona, Grain: entry.Action, Type: "career.level",
		Text:    "合成槽位条目 " + id + " 值 " + value,
		Subject: "self", Predicate: "career.level", Target: value,
		Kind: kind, Status: status, First: "2026-12-01", Last: "2026-12-04",
		Evidence: evs,
	}
}

// --- configuration ---------------------------------------------------------

func TestSettleV2ModeResolution(t *testing.T) {
	if got := NormalizeSettleV2(""); got != SettleV2Off {
		t.Fatalf("empty normalize = %q want off", got)
	}
	if got := NormalizeSettleV2("SHADOW"); got != SettleV2Shadow {
		t.Fatalf("uppercase shadow = %q", got)
	}
	if got := NormalizeSettleV2("on"); got != SettleV2On {
		t.Fatalf("on = %q", got)
	}
	if got := NormalizeSettleV2("bogus"); got != SettleV2Off {
		t.Fatalf("unknown must fall back to off, got %q", got)
	}

	cfg := Defaults()
	if cfg.SettleV2 != SettleV2Off || cfg.SettleV2Mode() != SettleV2Off || cfg.SettleV2Active() {
		t.Fatalf("defaults must be off/inactive: field=%q mode=%q active=%v", cfg.SettleV2, cfg.SettleV2Mode(), cfg.SettleV2Active())
	}
	cfg.SettleV2 = SettleV2Shadow
	if cfg.SettleV2Mode() != SettleV2Shadow || !cfg.SettleV2Active() {
		t.Fatalf("shadow resolution wrong: %q active=%v", cfg.SettleV2Mode(), cfg.SettleV2Active())
	}

	// Environment override wins over the saved setting, including unknown -> off.
	t.Setenv(SettleV2Env, "on")
	if cfg.SettleV2Mode() != SettleV2On {
		t.Fatalf("env override = %q want on", cfg.SettleV2Mode())
	}
	t.Setenv(SettleV2Env, "weird")
	if cfg.SettleV2Mode() != SettleV2Off {
		t.Fatalf("unknown env must normalize to off, got %q", cfg.SettleV2Mode())
	}

	// ParseConfig carries the manifest setting end to end.
	parsed, err := ParseConfig([]byte(`{"settle_v2":"shadow"}`))
	if err != nil {
		t.Fatal(err)
	}
	if parsed.SettleV2 != SettleV2Shadow {
		t.Fatalf("ParseConfig settle_v2 = %q", parsed.SettleV2)
	}
}

// --- slot inference ---------------------------------------------------------

func TestResolveEntrySlot(t *testing.T) {
	// Structured subject+predicate is the canonical slot key.
	e := wp14LevelEntry("e-struct", "synth-level-n", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth", "2026-12-04", 1, entry.WhoSelf, "user", nil))
	res, ok := ResolveEntrySlot(e)
	if !ok || res.Slot != "self|career.level" || !res.Core || res.Value != "synth-level-n" {
		t.Fatalf("structured resolution wrong: ok=%v res=%+v", ok, res)
	}
	if res.Spec.Slot != "career.level" || res.Spec.Cardinality != settle.CardinalitySingle {
		t.Fatalf("core spec wrong: %+v", res.Spec)
	}

	// A typed non-self namespace stays isolated from self core slots.
	other := wp14LevelEntry("e-other", "synth-level-p", entry.Candidate, entry.KindState)
	other.Subject = "person:synth-person"
	res2, ok := ResolveEntrySlot(other)
	if !ok || res2.Slot != "person:synth-person|career.level" || res2.Core {
		t.Fatalf("namespace isolation wrong: ok=%v res=%+v", ok, res2)
	}

	// Explicit slot flag wins and accepts a bare core name.
	flagged := &entry.Entry{ID: "e-flag", Facet: entry.Persona, Text: "x", Flags: []string{"slot:career.team"},
		Target: "合成团队"}
	res3, ok := ResolveEntrySlot(flagged)
	if !ok || res3.Slot != "self|career.team" || !res3.Core || res3.Value != "合成团队" {
		t.Fatalf("slot flag resolution wrong: ok=%v res=%+v", ok, res3)
	}

	// Text/type alias fallback maps a text-only transition seed to the core slot.
	transitionSeed := &entry.Entry{
		ID: "e-w0-text", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable,
		Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed,
		Type: "fact", Text: "合成种子过渡条目：本人职级按公司口径为 synth-level-n",
		Flags: []string{"seed:enkeep/w0", "portrait_dim:identity_stage"},
		Seed:  &entry.SeedInfo{ID: "w0", Kind: "fact"},
	}
	res4, ok := ResolveEntrySlot(transitionSeed)
	if !ok || res4.Slot != "self|career.level" || !res4.Core {
		t.Fatalf("transition seed alias resolution wrong: ok=%v res=%+v", ok, res4)
	}

	// A work-method facet with coincidental vocabulary is not pulled into self slots.
	tools := &entry.Entry{ID: "e-tools", Facet: entry.Tools, Text: "合成：编程语言的排序实现", Type: "tooling"}
	if _, ok := ResolveEntrySlot(tools); ok {
		t.Fatal("Tools-facet coincidental vocabulary must not resolve a self core slot")
	}

	// No signal at all -> not slot-bearing (stays on the legacy channel).
	plain := &entry.Entry{ID: "e-plain", Facet: entry.Interaction, Text: "合成一条普通协作规矩"}
	if _, ok := ResolveEntrySlot(plain); ok {
		t.Fatal("plain entry without slot signal must not resolve")
	}
}

func TestCorrectionEventForVerdictKeysMatch(t *testing.T) {
	e := wp14LevelEntry("e-mark", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/synth-mark", "2026-11-01", 3, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Quote = "合成原话：我的职级是 synth-level-m" }))
	at := "2026-12-05T09:00:00Z"
	tomb, ok := CorrectionEventForVerdict(e, ActWrong, at, settle.CorrectionByTool)
	if !ok {
		t.Fatal("tombstone builder failed")
	}
	if tomb.Type != settle.CorrectionTombstone || tomb.By != settle.CorrectionByTool || tomb.At != at {
		t.Fatalf("tombstone header wrong: %+v", tomb)
	}
	if tomb.Slot != "self|career.level" || tomb.ValueFP != settle.Fingerprint("self|career.level", "synth-level-m") {
		t.Fatalf("tombstone keys wrong: slot=%s fp=%s", tomb.Slot, tomb.ValueFP)
	}
	if tomb.Ref.Ref != "chats/synth-mark" || tomb.Ref.Day != "2026-11-01" || tomb.Ref.N != 3 {
		t.Fatalf("tombstone coord wrong: %+v", tomb.Ref)
	}
	if tomb.Quote == "" || len([]rune(tomb.Quote)) > settle.MaxCorrectionQuoteRunes {
		t.Fatalf("tombstone quote wrong: %q", tomb.Quote)
	}
	// Untombstone must carry the identical double keys.
	un, ok := CorrectionEventForVerdict(e, ActRight, at, settle.CorrectionByTool)
	if !ok || un.Type != settle.CorrectionUntombstone {
		t.Fatalf("untombstone builder failed: ok=%v ev=%+v", ok, un)
	}
	if un.ValueFP != tomb.ValueFP || un.Ref != tomb.Ref {
		t.Fatalf("untombstone keys must match tombstone: un=%+v tomb=%+v", un, tomb)
	}
	// Non-slot entry yields nothing.
	plain := &entry.Entry{ID: "e-plain", Facet: entry.Interaction, Text: "合成普通规矩",
		Evidence: []entry.Evidence{{Ref: "chats/x", Day: "2026-12-01"}}}
	if _, ok := CorrectionEventForVerdict(plain, ActWrong, at, settle.CorrectionByTool); ok {
		t.Fatal("non-slot entry must not produce a correction event")
	}
}

// --- off mode: total no-op --------------------------------------------------

func TestOffIsNoop(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2Off
	e := wp14LevelEntry("e-off", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/synth-off", "2026-11-01", 1, entry.WhoSelf, "user", nil))
	c.St.PutNewEntry(e)
	run := wp14Run()
	rep, err := c.RunSettleV2("2026-12-05", run)
	if err != nil || rep != nil {
		t.Fatalf("off must return nil report: rep=%v err=%v", rep, err)
	}
	if _, err := os.Stat(filepath.Join(c.St.Dir, SettleShadowSummaryFile)); !os.IsNotExist(err) {
		t.Fatalf("off mode must not write the shadow summary, stat err=%v", err)
	}
	if got := c.St.S.Entries[e.ID]; got.Status != entry.Stable || got.ValidTo != "" {
		t.Fatalf("off mode mutated the entry: status=%s validTo=%q", got.Status, got.ValidTo)
	}
	if len(run.Counts) != 0 {
		t.Fatalf("off mode must add no telemetry, counts=%v", run.Counts)
	}
}

// --- shadow mode: read-only full comparison --------------------------------

func TestShadowReportReadOnlyAndComplete(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2Shadow

	old := wp14LevelEntry("e-suite-a-old", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/synth-old", "2026-10-01", 1, entry.WhoSelf, "user", nil))
	newv := wp14LevelEntry("e-suite-a-new", "synth-level-n", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-new", "2026-12-04", 2, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Chg = true }))
	asr := wp14LevelEntry("e-suite-a-asr", "synth-level-o", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcRecording, "recordings/synth-rec", "2026-12-05", 1, entry.WhoSelf, "user", nil))
	for _, e := range []*entry.Entry{old, newv, asr} {
		c.St.PutNewEntry(e)
	}
	run := wp14Run()
	rep, err := c.RunSettleV2("2026-12-05", run)
	if err != nil {
		t.Fatal(err)
	}
	if rep == nil || rep.Mode != SettleV2Shadow || len(rep.Slots) != 1 {
		t.Fatalf("report wrong: %+v", rep)
	}
	sr := rep.Slots[0]
	if sr.Slot != "self|career.level" || !sr.Core || sr.Records != 3 {
		t.Fatalf("slot report header wrong: %+v", sr)
	}
	if sr.OldCurrent == nil || sr.OldCurrent.EntryID != old.ID || sr.OldCurrent.Value != "synth-level-m" {
		t.Fatalf("OldCurrent wrong: %+v", sr.OldCurrent)
	}
	if !sr.Flipped || sr.Filled {
		t.Fatalf("expected flipped not filled: flipped=%v filled=%v", sr.Flipped, sr.Filled)
	}
	if len(sr.NewCurrent) != 1 || sr.NewCurrent[0].Value != "synth-level-n" || sr.NewCurrent[0].RecordID != newv.ID {
		t.Fatalf("NewCurrent wrong: %+v", sr.NewCurrent)
	}
	if len(sr.Closed) != 1 || sr.Closed[0].ID != old.ID || sr.Closed[0].ValidTo != "2026-12-04" {
		t.Fatalf("Closed wrong: %+v", sr.Closed)
	}
	if len(sr.Disputed) != 1 || sr.Disputed[0].Value != "synth-level-o" || sr.Disputed[0].Reason != "lower_channel" {
		t.Fatalf("Disputed list wrong: %+v", sr.Disputed)
	}
	if rep.Totals.Flips != 1 || rep.Totals.Disputed != 1 || rep.Totals.Closed != 1 || rep.Totals.Dropped != 0 {
		t.Fatalf("totals wrong: %+v", rep.Totals)
	}
	// Telemetry through run.Counts.
	for k, want := range map[string]int{
		"settle_v2_mode_shadow": 1, "settle_v2_slots": 1, "settle_v2_core_slots": 1,
		"settle_v2_records": 3, "settle_v2_flips": 1, "settle_v2_disputed": 1, "settle_v2_closed": 1,
	} {
		if run.Counts[k] != want {
			t.Errorf("run.Counts[%q] = %d want %d (all=%v)", k, run.Counts[k], want, run.Counts)
		}
	}
	// Shadow must NOT mutate any stored entry.
	if got := c.St.S.Entries[old.ID]; got.ValidTo != "" || got.Status != entry.Stable {
		t.Fatalf("shadow mutated old entry: validTo=%q status=%s", got.ValidTo, got.Status)
	}
	if got := c.St.S.Entries[newv.ID]; got.Status != entry.Candidate {
		t.Fatalf("shadow mutated new entry status: %s", got.Status)
	}
	// content-free summary exists, carries fingerprints but no quotes/coordinates/text.
	summaryPath := filepath.Join(c.St.Dir, SettleShadowSummaryFile)
	b, err := os.ReadFile(summaryPath)
	if err != nil {
		t.Fatalf("shadow summary not written: %v", err)
	}
	s := string(b)
	if !strings.Contains(s, "self|career.level") || !strings.Contains(s, settle.Fingerprint("self|career.level", "synth-level-m")) {
		t.Fatal("summary must contain slot and old value fingerprint")
	}
	for _, banned := range []string{"合成", "chats/synth-old", "chats/synth-new", "recordings/synth-rec", "Quote"} {
		if strings.Contains(s, banned) {
			t.Fatalf("shadow summary contains banned substring %q: %s", banned, s)
		}
	}
	var file shadowSummaryFile
	if err := json.Unmarshal(b, &file); err != nil {
		t.Fatalf("summary not JSON: %v", err)
	}
	if len(file.Slots) != 1 || len(file.Slots[0].Disputed) != 1 || len(file.Slots[0].ClosedIDs) != 1 {
		t.Fatalf("summary projection wrong: %+v", file.Slots)
	}
}

// --- on mode: adjudication + closures + transition-seed retirement ----------------------

func TestOnAppliesDecisionAndRetiresSeed(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On

	transitionSeed := &entry.Entry{
		ID: "e-suite-a-w0-seed", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable,
		Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed, MemoryClass: entry.ClassCoreProfile,
		Type: "fact", Text: "合成种子过渡职级条目", Subject: "self", Predicate: "career.level", Target: "synth-level-n",
		First: "2026-12-01", Last: "2026-12-01",
		Flags: []string{"seed:enkeep/w0-career", "portrait_dim:identity_stage"},
		Seed:  &entry.SeedInfo{Source: "enkeep", ID: "w0-career", Kind: "fact", Confirmed: "2026-12-01", Expiring: "role"},
		Evidence: []entry.Evidence{wp14Evidence("seed", "seed/enkeep/w0-career", "2026-12-01", 0, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Authority = entry.AuthUserConfirmedSeed; ev.Quote = "合成种子原话" })},
		Verdicts: []entry.Verdict{{Mark: "right", At: "2026-12-01T00:00:00Z", By: "user"}},
	}
	reg := wp14LevelEntry("e-suite-a-reg", "synth-level-n", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-reg", "2026-12-02", 1, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Chg = true }))
	reg.Vt = &entry.ValidTime{F: "2026-12-02", P: entry.VTPrecDay, B: entry.VTBasisStated}
	oldWrong := wp14LevelEntry("e-suite-a-old-wrong", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/synth-oldwrong", "2026-10-01", 1, entry.WhoSelf, "user", nil))
	for _, e := range []*entry.Entry{transitionSeed, reg, oldWrong} {
		c.St.PutNewEntry(e)
	}
	run := wp14Run()
	rep, err := c.RunSettleV2("2026-12-05", run)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Mode != SettleV2On || rep.Totals.Closed != 1 {
		t.Fatalf("on report wrong: %+v", rep.Totals)
	}
	sr := rep.Slots[0]
	if len(sr.NewCurrent) != 1 || sr.NewCurrent[0].Value != "synth-level-n" {
		t.Fatalf("on slot current wrong: %+v", sr.NewCurrent)
	}
	if len(sr.Closed) != 1 || sr.Closed[0].ID != oldWrong.ID || sr.Closed[0].ValidTo != "2026-12-01" {
		t.Fatalf("on slot closure wrong: %+v", sr.Closed)
	}

	// The old wrong synth-level-m interval is closed and the entry retired via COW/event path.
	gotOld := c.St.S.Entries[oldWrong.ID]
	if gotOld.ValidTo != "2026-12-01" || gotOld.Status != entry.Retired {
		t.Fatalf("old wrong entry not closed/retired: validTo=%q status=%s", gotOld.ValidTo, gotOld.Status)
	}
	// The regular synth-level-n statement is promoted to stable as the adjudicated current.
	gotReg := c.St.S.Entries[reg.ID]
	if gotReg.Status != entry.Stable {
		t.Fatalf("regular current entry status = %s want stable", gotReg.Status)
	}
	// The transition seed is retired at the as-of day while remaining in state.
	gotTransitionSeed := c.St.S.Entries[transitionSeed.ID]
	if gotTransitionSeed == nil {
		t.Fatal("transition seed must be retained, not deleted")
	}
	if gotTransitionSeed.ValidTo != "2026-12-05" || gotTransitionSeed.Status != entry.Retired {
		t.Fatalf("transition seed not retired at as-of: validTo=%q status=%s", gotTransitionSeed.ValidTo, gotTransitionSeed.Status)
	}
	if !slices.Contains(gotTransitionSeed.Flags, flagSettleV2TransitionSeedRetired) {
		t.Fatalf("transition seed missing retirement flag: %v", gotTransitionSeed.Flags)
	}
	if run.Counts["settle_v2_w0_seed_retired"] != 1 || run.Counts["settle_v2_applied_closed"] != 1 {
		t.Fatalf("on telemetry wrong: transition seeds=%d closed=%d counts=%v",
			run.Counts["settle_v2_w0_seed_retired"], run.Counts["settle_v2_applied_closed"], run.Counts)
	}

	// Persistence round-trip: Save + reopen keeps the closures and statuses.
	if err := c.St.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	reopened, err := store.Open(c.St.Dir)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if re := reopened.S.Entries[transitionSeed.ID]; re == nil || re.Status != entry.Retired || re.ValidTo != "2026-12-05" {
		t.Fatalf("transition seed retirement did not persist: %+v", re)
	}
	if re := reopened.S.Entries[oldWrong.ID]; re == nil || re.Status != entry.Retired || re.ValidTo != "2026-12-01" {
		t.Fatalf("old closure did not persist: %+v", re)
	}
}

// Transition seeds stay active when no regular record supports the slot (retain on missing support).
func TestOnRetainsSeedWithoutRegularEvidence(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On
	transitionSeed := &entry.Entry{
		ID: "e-suite-a-w0-alone", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable,
		Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed,
		Subject: "self", Predicate: "career.level", Target: "synth-level-n",
		Seed: &entry.SeedInfo{ID: "w0-alone", Kind: "fact"},
		Evidence: []entry.Evidence{wp14Evidence("seed", "seed/enkeep/w0-alone", "2026-12-01", 0, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Authority = entry.AuthUserConfirmedSeed })},
	}
	c.St.PutNewEntry(transitionSeed)
	run := wp14Run()
	if _, err := c.RunSettleV2("2026-12-05", run); err != nil {
		t.Fatal(err)
	}
	got := c.St.S.Entries[transitionSeed.ID]
	if got.Status == entry.Retired || got.ValidTo != "" {
		t.Fatalf("transition seed without regular support must be retained: status=%s validTo=%q", got.Status, got.ValidTo)
	}
	if run.Counts["settle_v2_w0_seed_retired"] != 0 {
		t.Fatalf("no transition seed retirement expected, counts=%v", run.Counts)
	}
}

// User-pinned entries are never auto-closed by the v2 applier.
func TestOnSkipsUserOwnedClosure(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On
	pinned := wp14LevelEntry("e-pinned", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/synth-pinned", "2026-10-01", 1, entry.WhoSelf, "user", nil))
	pinned.Pinned = true
	challenger := wp14LevelEntry("e-challenger", "synth-level-n", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-challenger", "2026-12-04", 1, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Chg = true }))
	for _, e := range []*entry.Entry{pinned, challenger} {
		c.St.PutNewEntry(e)
	}
	run := wp14Run()
	if _, err := c.RunSettleV2("2026-12-05", run); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Entries[pinned.ID]; got.ValidTo != "" || got.Status != entry.Stable {
		t.Fatalf("pinned entry must not be auto-closed: %+v", got)
	}
	if run.Counts["settle_v2_closure_skipped_user_owned"] < 1 {
		t.Fatalf("expected user-owned skip telemetry, counts=%v", run.Counts)
	}
}

// --- tombstone replay through the bridge -------------------------------

func TestShadowTombstoneDropsReplayedValue(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2Shadow
	tomb := settle.CorrectionEvent{
		ID: "ct-suite-a-tomb", At: "2026-12-05T08:00:00Z", Type: settle.CorrectionTombstone,
		Slot: "self|career.level", ValueFP: settle.Fingerprint("self|career.level", "synth-level-m"),
		Ref: settle.CorrectionRef{Source: "S1", Ref: "chats/synth-wrong-line", Day: "2026-10-01", N: 3},
		By:  settle.CorrectionByTool,
	}
	if err := store.AppendCorrection(c.St.Dir, tomb); err != nil {
		t.Fatal(err)
	}
	wrong := wp14LevelEntry("e-suite-a-wrong-line", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/synth-wrong-line", "2026-10-01", 3, entry.WhoSelf, "user", nil))
	// Replayed old value under a new wording/coordinate (tombstone anti-resurrection case).
	replay := wp14LevelEntry("e-suite-a-replay", "synth-level-m", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-replay-day2", "2026-12-05", 9, entry.WhoSelf, "user", nil))
	for _, e := range []*entry.Entry{wrong, replay} {
		c.St.PutNewEntry(e)
	}
	rep, err := c.RunSettleV2("2026-12-05", wp14Run())
	if err != nil {
		t.Fatal(err)
	}
	sr := rep.Slots[0]
	droppedIDs := map[string]settle.DropReason{}
	for _, d := range sr.Dropped {
		droppedIDs[d.ID] = d.Reason
	}
	if reason, ok := droppedIDs[replay.ID]; !ok || reason != settle.DropTombstone {
		t.Fatalf("replayed old value must be dropped as tombstone: %+v", sr.Dropped)
	}
	if reason, ok := droppedIDs[wrong.ID]; !ok || reason != settle.DropTombstone {
		t.Fatalf("original wrong line must be dropped as tombstone: %+v", sr.Dropped)
	}
	// The tombstoned records also produce closures at the correction day.
	closedIDs := map[string]string{}
	for _, cl := range sr.Closed {
		closedIDs[cl.ID] = cl.ValidTo
	}
	if closedIDs[replay.ID] != "2026-12-05" && closedIDs[wrong.ID] != "2026-10-01" {
		t.Fatalf("tombstone closures wrong: %+v", sr.Closed)
	}
}

// --- fast fact cue ----------------------------------------------------------

func TestMatchesFastFactCue(t *testing.T) {
	yes := []string{
		"我职级不是 synth-level-m，现在是 synth-level-n",
		"我的职级改成 synth-level-o 了",
		"我最近搬到合成海滨城了",
		"我现在在合成城市甲工作",
		"我的岗位调整为合成岗位乙",
		"My career level is now synth-level-o",
		"She said my city changed to synth-city", // English alt needs slot noun + phrase; "city changed to"
	}
	for _, line := range yes {
		if !MatchesFastFactCue(line) {
			t.Errorf("fact cue should match %q", line)
		}
	}
	no := []string{
		"把磁盘清理一下",
		"我说过了，月季先浇透，别再施肥", // rule correction cue, not a fact-slot cue
		"今天天气不错，我们开个会吧",
		"请帮我写一个排序函数",
		"这个报错怎么修",
		"记得以后一律把番茄苗种在南墙下",
	}
	for _, line := range no {
		if MatchesFastFactCue(line) {
			t.Errorf("fact cue must not match %q", line)
		}
	}
	// The rule cue and the fact cue are independent classifiers.
	if matched, _ := MatchesFastCue("我职级不是 synth-level-m，现在是 synth-level-n", true, true); matched {
		t.Fatal("the fact line is not a legacy base/expanded cue by construction")
	}
}

func TestFastFactCorrectionEvents(t *testing.T) {
	base := &store.State{Entries: map[string]*entry.Entry{}}
	baseOld := wp14LevelEntry("e-base-level", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/synth-base", "2026-11-01", 1, entry.WhoSelf, "user", nil))
	base.Entries[baseOld.ID] = baseOld

	staged := &store.State{Entries: map[string]*entry.Entry{}}
	newE := wp14LevelEntry("e-fast-new-level", "synth-level-n", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-fast-new", "2026-12-04", 2, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Chg = true; ev.Quote = "合成：我现在是 synth-level-n" }))
	staged.Entries[newE.ID] = newE

	evs := FastFactCorrectionEvents(base, staged, "2026-12-05T08:00:00Z")
	if len(evs) != 1 {
		t.Fatalf("want 1 correction event, got %d: %+v", len(evs), evs)
	}
	ev := evs[0]
	if ev.Type != settle.CorrectionCorrect || ev.By != settle.CorrectionByUser {
		t.Fatalf("event type/by wrong: %+v", ev)
	}
	if ev.Slot != "self|career.level" || ev.NewValue != "synth-level-n" {
		t.Fatalf("event slot/new value wrong: %+v", ev)
	}
	if ev.ValueFP != settle.Fingerprint("self|career.level", "synth-level-m") {
		t.Fatalf("old value fp wrong: %s", ev.ValueFP)
	}
	if ev.Ref.Ref != "chats/synth-fast-new" || ev.Ref.Day != "2026-12-04" || ev.Ref.N != 2 {
		t.Fatalf("event ref wrong: %+v", ev.Ref)
	}
	if !strings.Contains(ev.Quote, "synth-level-n") {
		t.Fatalf("event quote should carry the short quote: %q", ev.Quote)
	}
	if reason := settle.ValidateCorrection(ev); reason != "" {
		t.Fatalf("generated event invalid: %s", reason)
	}

	// Same value -> no correction.
	same := &store.State{Entries: map[string]*entry.Entry{
		"e-same": wp14LevelEntry("e-same", "synth-level-m", entry.Candidate, entry.KindState,
			wp14Evidence(entry.SrcChat, "chats/synth-same", "2026-12-04", 1, entry.WhoSelf, "user", nil)),
	}}
	if got := FastFactCorrectionEvents(base, same, "2026-12-05T08:00:00Z"); len(got) != 0 {
		t.Fatalf("same value must not emit corrections: %+v", got)
	}

	// Off-table slot -> not considered by the core-slot fast detector.
	offTable := &store.State{Entries: map[string]*entry.Entry{}}
	ot := wp14LevelEntry("e-offtable", "X", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-ot", "2026-12-04", 1, entry.WhoSelf, "user", nil))
	ot.Predicate = "custom.attr"
	offTable.Entries[ot.ID] = ot
	if got := FastFactCorrectionEvents(base, offTable, "2026-12-05T08:00:00Z"); len(got) != 0 {
		t.Fatalf("off-table slot must not emit core correction events: %+v", got)
	}

	// No base incumbent (empty slot fill) -> no tombstone/correct event here.
	emptyBase := &store.State{Entries: map[string]*entry.Entry{}}
	if got := FastFactCorrectionEvents(emptyBase, staged, "2026-12-05T08:00:00Z"); len(got) != 0 {
		t.Fatalf("empty base slot must not emit correction: %+v", got)
	}
}

// RunFast integration: the fact-cue line admits the unit only when settle_v2
// is active; in off mode the same line is invisible to the fast trigger.
func TestRunFastFactCueGatedByMode(t *testing.T) {
	build := func(t *testing.T, mode string) (*Curator, *store.Store, *stub.Model) {
		t.Helper()
		dir := t.TempDir()
		if err := os.CopyFS(dir, os.DirFS("../../testdata/sample")); err != nil {
			t.Fatal(err)
		}
		conv := filepath.Join(dir, "chats", "persona-1")
		if err := os.MkdirAll(filepath.Join(conv, "messages"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(conv, "meta.json"),
			[]byte(`{"source":"persona","kind":"assistant","name":"助手","id":"persona-1"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		day := filepath.Join(conv, "messages", "2026-11-09.md")
		content := "# 2026-11-09\n\n" +
			"- 09:00 我: 把磁盘清理一下\n" +
			"- 09:01 助手: 要开始吗？\n" +
			"- 09:02 我: 我职级不是 synth-level-m，现在是 synth-level-n\n"
		if err := os.WriteFile(day, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		fx, err := kbsrc.LoadFixture(dir)
		if err != nil {
			t.Fatal(err)
		}
		st, err := store.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		m := &stub.Model{}
		now := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
		c := &Curator{Src: fx, Model: m, St: st, Cfg: Defaults(), Loc: time.UTC, Now: func() time.Time { return now }}
		c.Cfg.SettleV2 = mode
		return c, st, m
	}

	// off: the fact line is not a legacy cue and the fact expansion is disabled.
	cOff, _, mOff := build(t, SettleV2Off)
	nOff, err := cOff.RunFast(context.Background())
	if err != nil {
		t.Fatalf("off RunFast: %v", err)
	}
	if nOff != 0 || mOff.Calls["daily"] != 0 {
		t.Fatalf("off mode must not trigger fast digestion for the fact line: n=%d calls=%v", nOff, mOff.Calls)
	}

	// shadow: the fact cue admits the unit and the model digest runs.
	cShadow, stShadow, mShadow := build(t, SettleV2Shadow)
	nShadow, err := cShadow.RunFast(context.Background())
	if err != nil {
		t.Fatalf("shadow RunFast: %v", err)
	}
	if nShadow < 1 || mShadow.Calls["daily"] == 0 {
		t.Fatalf("shadow mode should digest the fact-cue unit: n=%d calls=%v", nShadow, mShadow.Calls)
	}
	seen, _ := stShadow.FastSeenOverlay()
	if seen["chats/persona-1@2026-11-09"] < 3 {
		t.Fatalf("fact unit cursor not advanced: %v", seen)
	}
	// Shadow mode must never persist fast-derived CorrectionCorrect
	// events to the authoritative corrections.jsonl.
	if _, err := os.Stat(filepath.Join(stShadow.Dir, store.CorrectionsFile)); !os.IsNotExist(err) {
		t.Fatalf("shadow RunFast must not write corrections.jsonl, stat err=%v", err)
	}
	// The shadow telemetry key is recorded on the fast run when it is persisted
	// (the minimal stub fixture may keep no observations and thus not append the
	// run to S.Runs; the mode-gate unit test TestFastCorrectionModeGate
	// asserts the key is set on the run passed by RunFast). If a fast run is
	// present, its shadow count must be zero for this empty-base fixture.
	for _, r := range stShadow.S.Runs {
		if r.Kind == "fast" && r.Counts != nil {
			if v, ok := r.Counts["fast_fact_corrections_shadow"]; ok && v != 0 {
				t.Fatalf("fast_fact_corrections_shadow = %d, want 0", v)
			}
		}
	}
}

// --- fast correction, alias precision, and closure regressions -------------------

func wp14R1BaseState() *store.State {
	base := &store.State{Entries: map[string]*entry.Entry{}}
	old := wp14LevelEntry("e-suite-b-base-level", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/suite-b-base", "2026-11-01", 1, entry.WhoSelf, "user", nil))
	base.Entries[old.ID] = old
	return base
}

func wp14R1StagedSlot(id, slot, value string, evs ...entry.Evidence) *store.State {
	e := &entry.Entry{
		ID: id, Facet: entry.Persona, Grain: entry.Action, Type: "career.level",
		Text: "合成 R1 槽位 " + id, Subject: "self", Predicate: slot, Target: value,
		Status: entry.Candidate, First: "2026-12-04", Last: "2026-12-05", Evidence: evs,
	}
	return &store.State{Entries: map[string]*entry.Entry{id: e}}
}

func wp14R1SelfRow(src, ref, day string, n int, mod func(*entry.Evidence)) entry.Evidence {
	return wp14Evidence(src, ref, day, n, entry.WhoSelf, "user", mod)
}

// FastFactCorrectionEvents must enforce the channel, fuse, single-slot, and
// new-output guards so C3 ASR, plain C2, untrusted sessions, C4 derived,
// multi slots, and stock entries never produce a CorrectionCorrect.
func TestFastFactCorrectionGuards(t *testing.T) {
	const now = "2026-12-05T08:00:00Z"
	base := wp14R1BaseState()
	cases := []struct {
		name  string
		slot  string
		value string
		evs   []entry.Evidence
		want  int
	}{
		{"c3 asr recording", "career.level", "synth-level-n", []entry.Evidence{
			wp14R1SelfRow(entry.SrcRecording, "recordings/suite-b-rec", "2026-12-05", 1, nil)}, 0},
		{"plain c2 without chg", "career.level", "synth-level-n", []entry.Evidence{
			wp14R1SelfRow(entry.SrcChat, "chats/suite-b-c2", "2026-12-05", 1, nil)}, 0},
		{"untrusted meta-dev session chg c2", "career.level", "synth-level-n", []entry.Evidence{
			wp14R1SelfRow(entry.SrcChat, "chats/suite-b-meta", "2026-12-05", 1, func(ev *entry.Evidence) {
				ev.SessionClass = entry.SessionMetaDev
				ev.Chg = true
			})}, 0},
		{"c4 derived assistant row", "career.level", "synth-level-n", []entry.Evidence{
			wp14Evidence(entry.SrcAssistant, "chats/suite-b-ai", "2026-12-05", 1, "", "assistant",
				func(ev *entry.Evidence) { ev.Authority = entry.AuthAIInferred })}, 0},
		{"c2 with chg qualifies", "career.level", "synth-level-n", []entry.Evidence{
			wp14R1SelfRow(entry.SrcChat, "chats/suite-b-chg", "2026-12-05", 2, func(ev *entry.Evidence) { ev.Chg = true })}, 1},
		{"c1 direct correction qualifies", "career.level", "synth-level-o", []entry.Evidence{
			wp14R1SelfRow(entry.SrcChat, "chats/suite-b-c1", "2026-12-05", 3,
				func(ev *entry.Evidence) { ev.Authority = entry.AuthDirectSelfCorrection })}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			staged := wp14R1StagedSlot("e-suite-b-staged-"+tc.name, tc.slot, tc.value, tc.evs...)
			evs := FastFactCorrectionEvents(base, staged, now)
			if len(evs) != tc.want {
				t.Fatalf("want %d events got %d: %+v", tc.want, len(evs), evs)
			}
			if tc.want == 1 {
				if evs[0].ValueFP != settle.Fingerprint("self|career.level", "synth-level-m") {
					t.Fatalf("old value fingerprint wrong: %s", evs[0].ValueFP)
				}
				if evs[0].NewValue != tc.value || evs[0].Type != settle.CorrectionCorrect ||
					evs[0].By != settle.CorrectionByUser {
					t.Fatalf("event payload wrong: %+v", evs[0])
				}
				if reason := settle.ValidateCorrection(evs[0]); reason != "" {
					t.Fatalf("generated event invalid: %s", reason)
				}
			}
		})
	}

	// Multi core slot: a new alias value must not tombstone the old member.
	multiBase := &store.State{Entries: map[string]*entry.Entry{}}
	oldAlias := &entry.Entry{
		ID: "e-suite-b-old-alias", Facet: entry.Persona, Subject: "self", Predicate: "identity.aliases",
		Target: "合成旧别名", Status: entry.Stable,
		Evidence: []entry.Evidence{wp14Evidence(entry.SrcChat, "chats/suite-b-alias-old", "2026-11-01", 1, entry.WhoSelf, "user", nil)},
	}
	multiBase.Entries[oldAlias.ID] = oldAlias
	multiStaged := wp14R1StagedSlot("e-suite-b-new-alias", "identity.aliases", "合成新别名",
		wp14R1SelfRow(entry.SrcChat, "chats/suite-b-alias-new", "2026-12-05", 1,
			func(ev *entry.Evidence) { ev.Chg = true }))
	if evs := FastFactCorrectionEvents(multiBase, multiStaged, now); len(evs) != 0 {
		t.Fatalf("multi core slot must not emit correction events: %+v", evs)
	}

	// Stock entry already in base with no new evidence rows must not re-trigger.
	stockStaged := &store.State{Entries: map[string]*entry.Entry{}}
	stock := wp14LevelEntry("e-suite-b-base-level", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/suite-b-base", "2026-11-01", 1, entry.WhoSelf, "user", nil))
	stockStaged.Entries[stock.ID] = stock
	if evs := FastFactCorrectionEvents(base, stockStaged, now); len(evs) != 0 {
		t.Fatalf("stock entry without new evidence must not trigger: %+v", evs)
	}
}

// Mode gate: shadow records telemetry without writing corrections.jsonl;
// on persists the derived event and counts it.
func TestFastCorrectionModeGate(t *testing.T) {
	const now = "2026-12-05T08:00:00Z"
	base := wp14R1BaseState()
	staged := wp14R1StagedSlot("e-suite-b-gate-new", "career.level", "synth-level-n",
		wp14R1SelfRow(entry.SrcChat, "chats/suite-b-gate", "2026-12-05", 1,
			func(ev *entry.Evidence) { ev.Chg = true }))

	cShadow, _ := newCurator(t, nil, "review")
	cShadow.Cfg.SettleV2 = SettleV2Shadow
	runShadow := wp14Run()
	cShadow.recordFastFactCorrections(base, staged, runShadow, now)
	if _, err := os.Stat(filepath.Join(cShadow.St.Dir, store.CorrectionsFile)); !os.IsNotExist(err) {
		t.Fatalf("shadow gate must not write corrections.jsonl: stat err=%v", err)
	}
	if runShadow.Counts["fast_fact_corrections_shadow"] != 1 {
		t.Fatalf("shadow count = %d want 1 (counts=%v)", runShadow.Counts["fast_fact_corrections_shadow"], runShadow.Counts)
	}

	cOn, _ := newCurator(t, nil, "review")
	cOn.Cfg.SettleV2 = SettleV2On
	runOn := wp14Run()
	cOn.recordFastFactCorrections(base, staged, runOn, now)
	evs, issues, err := store.LoadCorrections(cOn.St.Dir)
	if err != nil || issues != 0 || len(evs) != 1 {
		t.Fatalf("on gate should persist 1 event: evs=%d issues=%d err=%v", len(evs), issues, err)
	}
	if runOn.Counts["fast_fact_corrections"] != 1 {
		t.Fatalf("on count = %d want 1 (counts=%v)", runOn.Counts["fast_fact_corrections"], runOn.Counts)
	}
}

// Bare generic words must not bind ordinary opinion sentences to core
// slots, while high-precision attribute phrases still resolve.
func TestAliasTableRemovesBareGenericWords(t *testing.T) {
	bare := []string{
		"苗圃团队按地块分工，每人照看三垄菜畦",
		"海边城市的果园四月开始疏花，五月套袋",
		"图书馆各部门轮流整理旧报刊",
		"他担任过多个不同角色",
		"果园里的孩子还小，帮忙捡落果",
		"两个小孩的日常很热闹",
		"the team sorts the orchard crates",
		"the department ships weekly",
		"my alias is an old handle",
		"a nickname stuck since school",
	}
	for _, text := range bare {
		e := &entry.Entry{ID: "e-suite-b-bare", Facet: entry.Persona, Text: text}
		if res, ok := ResolveEntrySlot(e); ok {
			t.Errorf("bare generic text %q must not resolve a core slot, got %+v", text, res)
		}
	}
	precise := []struct {
		text string
		slot string
	}{
		{"当前职级是 synth-level-c", "self|career.level"},
		{"所在团队是合成组甲", "self|career.team"},
		{"现居合成海滨城", "self|loc.city"},
		{"我的别名是合成小码", "self|identity.aliases"},
		{"当前所在部门是合成部乙", "self|career.team"},
	}
	for _, tc := range precise {
		e := &entry.Entry{ID: "e-suite-b-precise", Facet: entry.Persona, Text: tc.text}
		res, ok := ResolveEntrySlot(e)
		if !ok || res.Slot != tc.slot || !res.Core {
			t.Errorf("precise text %q should resolve %s, got ok=%v res=%+v", tc.text, tc.slot, ok, res)
		}
	}
	// Model-inferred readings never use the weak text alias.
	inf := &entry.Entry{ID: "e-suite-b-inf", Facet: entry.Persona, Inferred: true, Text: "推断其职级可能是 synth-level-n"}
	if _, ok := ResolveEntrySlot(inf); ok {
		t.Fatal("inferred entry must not bind a core slot via text alias")
	}
}

// Closures sync e.Vt.T, and a second day neither oscillates nor
// re-closes the retired entries.
func TestClosureSyncsVtAndTwoDayIdempotent(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On
	oldWrong := wp14LevelEntry("e-suite-b-day-old", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/suite-b-day-old", "2026-10-01", 1, entry.WhoSelf, "user", nil))
	transitionSeed := &entry.Entry{
		ID: "e-suite-b-day-w0", Facet: entry.Persona, Grain: entry.Class, Status: entry.Stable,
		Origin: entry.Seed, TrustLevel: entry.SeedTrustUserConfirmed, MemoryClass: entry.ClassCoreProfile,
		Type: "fact", Text: "合成过渡种子职级", Subject: "self", Predicate: "career.level", Target: "synth-level-n",
		First: "2026-12-01", Last: "2026-12-01",
		Flags: []string{"seed:enkeep/suite-b-w0", "portrait_dim:identity_stage"},
		Seed:  &entry.SeedInfo{Source: "enkeep", ID: "suite-b-w0", Kind: "fact", Confirmed: "2026-12-01", Expiring: "role"},
		Evidence: []entry.Evidence{wp14Evidence("seed", "seed/enkeep/suite-b-w0", "2026-12-01", 0, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Authority = entry.AuthUserConfirmedSeed })},
		Verdicts: []entry.Verdict{{Mark: "right", At: "2026-12-01T00:00:00Z", By: "user"}},
	}
	reg := wp14LevelEntry("e-suite-b-day-reg", "synth-level-n", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/suite-b-day-reg", "2026-12-02", 1, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Chg = true }))
	reg.Vt = &entry.ValidTime{F: "2026-12-02", P: entry.VTPrecDay, B: entry.VTBasisStated}
	for _, e := range []*entry.Entry{oldWrong, transitionSeed, reg} {
		c.St.PutNewEntry(e)
	}

	run1 := wp14Run()
	rep1, err := c.RunSettleV2("2026-12-05", run1)
	if err != nil {
		t.Fatal(err)
	}
	if rep1.Totals.AppliedClosed != 1 || rep1.Totals.TransitionSeedsRetired != 1 {
		t.Fatalf("day1 totals wrong: %+v", rep1.Totals)
	}
	gotOld := c.St.S.Entries[oldWrong.ID]
	if gotOld.Vt == nil || gotOld.Vt.T != "2026-12-01" {
		t.Fatalf("old closure must sync Vt.T=2026-12-01, got Vt=%+v", gotOld.Vt)
	}
	gotTransitionSeed := c.St.S.Entries[transitionSeed.ID]
	if gotTransitionSeed.Vt == nil || gotTransitionSeed.Vt.T != "2026-12-05" {
		t.Fatalf("transition seed retirement must sync Vt.T=2026-12-05, got Vt=%+v", gotTransitionSeed.Vt)
	}
	if gotTransitionSeed.Status != entry.Retired || !slices.Contains(gotTransitionSeed.Flags, flagSettleV2TransitionSeedRetired) {
		t.Fatalf("transition seed not retired/flagged: status=%s flags=%v", gotTransitionSeed.Status, gotTransitionSeed.Flags)
	}
	if gotReg := c.St.S.Entries[reg.ID]; gotReg.Status != entry.Stable {
		t.Fatalf("regular current should be stable after day1: %s", gotReg.Status)
	}

	// Day 2: closed/retired rows are filtered; no flip-back and no re-close.
	run2 := wp14Run()
	rep2, err := c.RunSettleV2("2026-12-06", run2)
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Totals.Slots != 1 || rep2.Totals.Records != 1 {
		t.Fatalf("day2 should settle only the live regular entry: %+v", rep2.Totals)
	}
	if rep2.Totals.Closed != 0 || rep2.Totals.AppliedClosed != 0 || rep2.Totals.TransitionSeedsRetired != 0 {
		t.Fatalf("day2 must not re-close anything: %+v", rep2.Totals)
	}
	if got := c.St.S.Entries[oldWrong.ID]; got.Status != entry.Retired || got.Vt.T != "2026-12-01" {
		t.Fatalf("old entry oscillated: status=%s vt=%+v", got.Status, got.Vt)
	}
	if got := c.St.S.Entries[transitionSeed.ID]; got.Status != entry.Retired || got.Vt.T != "2026-12-05" {
		t.Fatalf("transition seed oscillated: status=%s vt=%+v", got.Status, got.Vt)
	}
	if got := c.St.S.Entries[reg.ID]; got.Status != entry.Stable {
		t.Fatalf("regular current must stay stable: %s", got.Status)
	}
	if run2.Counts["settle_v2_applied_closed"] != 0 {
		t.Fatalf("day2 applied_closed count = %d", run2.Counts["settle_v2_applied_closed"])
	}
}

// Deleted entries and legacy wrong-verdict counter-examples (without a
// corrections.jsonl event) are never resurrected by RunSettleV2.
func TestRunSettleV2SkipsDeletedAndPreWrong(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On
	dead := wp14LevelEntry("e-suite-b-deleted", "synth-level-l", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/suite-b-dead", "2026-10-01", 1, entry.WhoSelf, "user", nil))
	dead.Deleted = true
	preWrong := wp14LevelEntry("e-suite-b-prewrong", "synth-level-k", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/suite-b-prewrong", "2026-10-02", 1, entry.WhoSelf, "user", nil))
	preWrong.Verdicts = []entry.Verdict{{Mark: ActWrong, At: "2026-11-01T00:00:00Z", By: "user"}}
	live := wp14LevelEntry("e-suite-b-live", "synth-level-n", entry.Stable, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/suite-b-live", "2026-12-04", 1, entry.WhoSelf, "user", nil))
	for _, e := range []*entry.Entry{dead, preWrong, live} {
		c.St.PutNewEntry(e)
	}
	rep, err := c.RunSettleV2("2026-12-05", wp14Run())
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Slots) != 1 || rep.Slots[0].Records != 1 {
		t.Fatalf("only the live entry should be settled: %+v", rep.Slots)
	}
	sr := rep.Slots[0]
	if len(sr.NewCurrent) != 1 || sr.NewCurrent[0].Value != "synth-level-n" {
		t.Fatalf("current wrong: %+v", sr.NewCurrent)
	}
	if len(sr.Closed) != 0 {
		t.Fatalf("dead/wrong entries must not produce closures: %+v", sr.Closed)
	}
	if c.St.S.Entries[dead.ID].Deleted != true {
		t.Fatal("deleted entry was mutated")
	}
	if got := c.St.S.Entries[preWrong.ID]; len(got.Verdicts) != 1 || got.Verdicts[0].Mark != ActWrong {
		t.Fatalf("pre-wrong entry must be untouched: %+v", got.Verdicts)
	}
}

// A skipped user-owned closure accumulates in both the report total
// and the run telemetry exactly once.
func TestSkippedUserOwnedCounted(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On
	pinned := wp14LevelEntry("e-suite-b-pinned", "synth-level-m", entry.Stable, "",
		wp14Evidence(entry.SrcChat, "chats/suite-b-pinned", "2026-10-01", 1, entry.WhoSelf, "user", nil))
	pinned.Pinned = true
	challenger := wp14LevelEntry("e-suite-b-chall", "synth-level-n", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/suite-b-chall", "2026-12-04", 1, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Chg = true }))
	c.St.PutNewEntry(pinned)
	c.St.PutNewEntry(challenger)
	run := wp14Run()
	rep, err := c.RunSettleV2("2026-12-05", run)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Totals.SkippedUserOwned != 1 {
		t.Fatalf("rep.Totals.SkippedUserOwned = %d want 1", rep.Totals.SkippedUserOwned)
	}
	if run.Counts["settle_v2_closure_skipped_user_owned"] != 1 {
		t.Fatalf("run skip count = %d want 1 (counts=%v)", run.Counts["settle_v2_closure_skipped_user_owned"], run.Counts)
	}
	if got := c.St.S.Entries[pinned.ID]; got.ValidTo != "" || got.Status != entry.Stable {
		t.Fatalf("pinned entry must remain open/stable: validTo=%q status=%s", got.ValidTo, got.Status)
	}
}

// TestSettleV2OnDoesNotPromoteAllHistoryEntries verifies that settle_v2=on
// never promotes all-history Candidate entries to Stable (including on an empty
// stable core slot where the pure settler emits an Era=history fill, or when a
// history entry shares the same value as a live winner), while normal live
// settlement, promotion, closure, and transition-seed retention stay unchanged.
func TestSettleV2OnDoesNotPromoteAllHistoryEntries(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On

	// 1. Empty stable core slot (bio.hometown) populated solely by an all-history Candidate.
	histHometown := &entry.Entry{
		ID:        "h3-synth-hometown",
		Facet:     entry.Persona,
		Grain:     entry.Action,
		Type:      "bio.hometown",
		Subject:   "self",
		Predicate: "bio.hometown",
		Target:    "Synth Archive Town",
		Text:      "My hometown is Synth Archive Town.",
		Kind:      entry.KindState,
		Status:    entry.Candidate,
		Origin:    entry.Behavior,
		First:     "2019-05-01",
		Last:      "2019-05-01",
		Vt:        &entry.ValidTime{F: "2019-05", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
		Evidence: []entry.Evidence{
			wp14Evidence(entry.SrcChat, "chats/synth-hist", "2019-05-01", 1, entry.WhoSelf, "user",
				func(ev *entry.Evidence) { ev.Era = entry.EraHistory }),
		},
	}

	// 2. Live volatile slot (career.level) with an incumbent closed by a live challenger,
	//    plus an all-history entry asserting the exact same winning value.
	liveOld := wp14LevelEntry("e-live-old", "synth-level-a", entry.Stable, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-live-old", "2026-10-01", 1, entry.WhoSelf, "user", nil))
	liveOld.Vt = &entry.ValidTime{F: "2026-10-01", P: entry.VTPrecDay, B: entry.VTBasisStated}

	liveNew := wp14LevelEntry("e-live-new", "synth-level-b", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-live-new", "2026-12-04", 1, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Chg = true }))
	liveNew.Vt = &entry.ValidTime{F: "2026-12-04", P: entry.VTPrecDay, B: entry.VTBasisStated}

	histSameVal := wp14LevelEntry("h3-same-val", "synth-level-b", entry.Candidate, entry.KindState,
		wp14Evidence(entry.SrcChat, "chats/synth-hist-lvl", "2019-06-01", 1, entry.WhoSelf, "user",
			func(ev *entry.Evidence) { ev.Era = entry.EraHistory }))
	histSameVal.Vt = &entry.ValidTime{F: "2019-06-01", P: entry.VTPrecDay, B: entry.VTBasisEvent}

	// 3. Transition seed on a stable core slot (edu.highest) corroborated ONLY by
	//    an all-history entry must NOT be retired (history is not live corroboration).
	seedEdu := &entry.Entry{
		ID:         "seed-edu-1",
		Facet:      entry.Persona,
		Grain:      entry.Action,
		Type:       "edu.highest",
		Subject:    "self",
		Predicate:  "edu.highest",
		Target:     "Synth Masters",
		Text:       "My highest education is Synth Masters.",
		Kind:       entry.KindState,
		Status:     entry.Stable,
		Origin:     entry.Seed,
		TrustLevel: entry.SeedTrustUserConfirmed,
		Seed:       &entry.SeedInfo{Source: "onboarding", Confirmed: "2026-11-01"},
		Evidence: []entry.Evidence{
			wp14Evidence("seed", "seed/onboarding/edu", "2026-11-01", 0, entry.WhoSelf, "user", nil),
		},
	}
	histEdu := &entry.Entry{
		ID:        "h3-synth-edu",
		Facet:     entry.Persona,
		Grain:     entry.Action,
		Type:      "edu.highest",
		Subject:   "self",
		Predicate: "edu.highest",
		Target:    "Synth Masters",
		Text:      "My highest education is Synth Masters.",
		Kind:      entry.KindState,
		Status:    entry.Candidate,
		Origin:    entry.Behavior,
		Evidence: []entry.Evidence{
			wp14Evidence(entry.SrcChat, "chats/synth-hist-edu", "2018-09-01", 1, entry.WhoSelf, "user",
				func(ev *entry.Evidence) { ev.Era = entry.EraHistory }),
		},
	}

	c.St.PutNewEntry(histHometown)
	c.St.PutNewEntry(liveOld)
	c.St.PutNewEntry(liveNew)
	c.St.PutNewEntry(histSameVal)
	c.St.PutNewEntry(seedEdu)
	c.St.PutNewEntry(histEdu)

	run := wp14Run()
	if _, err := c.RunSettleV2("2026-12-05", run); err != nil {
		t.Fatalf("RunSettleV2: %v", err)
	}

	if got := c.St.S.Entries[histHometown.ID]; got.Status != entry.Candidate {
		t.Fatalf("all-history empty stable core slot must remain Candidate, got %s", got.Status)
	}
	if got := c.St.S.Entries[histSameVal.ID]; got.Status != entry.Candidate {
		t.Fatalf("all-history entry matching live winner must remain Candidate, got %s", got.Status)
	}
	if got := c.St.S.Entries[histEdu.ID]; got.Status != entry.Candidate {
		t.Fatalf("all-history entry matching seed must remain Candidate, got %s", got.Status)
	}
	if got := c.St.S.Entries[liveNew.ID]; got.Status != entry.Stable {
		t.Fatalf("live challenger must still promote to Stable, got %s", got.Status)
	}
	if got := c.St.S.Entries[liveOld.ID]; got.Status != entry.Retired || got.ValidTo == "" {
		t.Fatalf("superseded live incumbent must still close, got status=%s validTo=%q", got.Status, got.ValidTo)
	}
	if got := c.St.S.Entries[seedEdu.ID]; got.Status != entry.Stable || slices.Contains(got.Flags, flagSettleV2TransitionSeedRetired) {
		t.Fatalf("transition seed must not retire solely on all-history corroboration, got status=%s flags=%v", got.Status, got.Flags)
	}
}

// TestSettleV2OnHistoryCurrentAndClosureDoNotMutateEntries verifies that under
// settle_v2=on:
//  1. a history-era fill on an empty stable core slot never downgrades or writes
//     a dropped live/mixed Stable entry that shares the same value;
//  2. history-vs-history closures emitted by adjudicateHistoryEra never retire
//     or stamp ValidTo on all-history Candidate entries.
func TestSettleV2OnHistoryCurrentAndClosureDoNotMutateEntries(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	c.Cfg.SettleV2 = SettleV2On

	// 1. Dropped live Stable entry (unbound third-party speaker) sharing the exact
	//    same value as a qualified history-era fill on empty stable slot bio.hometown.
	droppedLiveStable := &entry.Entry{
		ID:        "live-dropped-hometown",
		Facet:     entry.Persona,
		Grain:     entry.Action,
		Type:      "bio.hometown",
		Subject:   "self",
		Predicate: "bio.hometown",
		Target:    "Synth Archive Town",
		Text:      "My hometown is Synth Archive Town.",
		Kind:      entry.KindState,
		Status:    entry.Stable,
		Origin:    entry.Behavior,
		First:     "2026-10-01",
		Last:      "2026-10-01",
		Evidence: []entry.Evidence{
			wp14Evidence(entry.SrcChat, "chats/synth-other", "2026-10-01", 1, "person:synth-third", "user", nil),
		},
	}
	histFill := &entry.Entry{
		ID:        "h3-fill-hometown",
		Facet:     entry.Persona,
		Grain:     entry.Action,
		Type:      "bio.hometown",
		Subject:   "self",
		Predicate: "bio.hometown",
		Target:    "Synth Archive Town",
		Text:      "My hometown is Synth Archive Town.",
		Kind:      entry.KindState,
		Status:    entry.Candidate,
		Origin:    entry.Behavior,
		First:     "2019-05-01",
		Last:      "2019-05-01",
		Vt:        &entry.ValidTime{F: "2019-05", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
		Evidence: []entry.Evidence{
			wp14Evidence(entry.SrcChat, "chats/synth-hist", "2019-05-01", 1, entry.WhoSelf, "user",
				func(ev *entry.Evidence) { ev.Era = entry.EraHistory }),
		},
	}

	// 2. Two competing all-history Candidate entries on single-value slot edu.highest
	//    where the newer entry carries Chg=true so adjudicateHistoryEra emits a closure.
	histEduOld := &entry.Entry{
		ID:        "h3-edu-old",
		Facet:     entry.Persona,
		Grain:     entry.Action,
		Type:      "edu.highest",
		Subject:   "self",
		Predicate: "edu.highest",
		Target:    "Synth Bachelors",
		Text:      "My highest education is Synth Bachelors.",
		Kind:      entry.KindState,
		Status:    entry.Candidate,
		Origin:    entry.Behavior,
		First:     "2012-06-01",
		Last:      "2012-06-01",
		Vt:        &entry.ValidTime{F: "2012-06", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
		Evidence: []entry.Evidence{
			wp14Evidence(entry.SrcChat, "chats/synth-hist-old", "2012-06-01", 1, entry.WhoSelf, "user",
				func(ev *entry.Evidence) { ev.Era = entry.EraHistory }),
		},
	}
	histEduNew := &entry.Entry{
		ID:        "h3-edu-new",
		Facet:     entry.Persona,
		Grain:     entry.Action,
		Type:      "edu.highest",
		Subject:   "self",
		Predicate: "edu.highest",
		Target:    "Synth Masters",
		Text:      "My highest education is Synth Masters.",
		Kind:      entry.KindState,
		Status:    entry.Candidate,
		Origin:    entry.Behavior,
		First:     "2016-06-01",
		Last:      "2016-06-01",
		Vt:        &entry.ValidTime{F: "2016-06", P: entry.VTPrecMonth, B: entry.VTBasisEvent},
		Evidence: []entry.Evidence{
			wp14Evidence(entry.SrcChat, "chats/synth-hist-new", "2016-06-01", 1, entry.WhoSelf, "user",
				func(ev *entry.Evidence) {
					ev.Era = entry.EraHistory
					ev.Chg = true
				}),
		},
	}

	c.St.PutNewEntry(droppedLiveStable)
	c.St.PutNewEntry(histFill)
	c.St.PutNewEntry(histEduOld)
	c.St.PutNewEntry(histEduNew)

	run := wp14Run()
	rep, err := c.RunSettleV2("2026-12-05", run)
	if err != nil {
		t.Fatalf("RunSettleV2: %v", err)
	}

	if got := c.St.S.Entries[droppedLiveStable.ID]; got.Status != entry.Stable {
		t.Fatalf("history-era fill must not downgrade dropped live Stable entry, got %s", got.Status)
	}
	if run.Counts["settle_v2_status_candidate"] != 0 || run.Counts["settle_v2_status_stable"] != 0 {
		t.Fatalf("history-era fill must emit zero status patches, got counts=%v", run.Counts)
	}
	if got := c.St.S.Entries[histFill.ID]; got.Status != entry.Candidate {
		t.Fatalf("history fill entry must stay Candidate, got %s", got.Status)
	}
	if got := c.St.S.Entries[histEduOld.ID]; got.Status != entry.Candidate || got.ValidTo != "" {
		t.Fatalf("history-vs-history closure must not retire all-history entry, got status=%s validTo=%q", got.Status, got.ValidTo)
	}
	if got := c.St.S.Entries[histEduNew.ID]; got.Status != entry.Candidate || got.ValidTo != "" {
		t.Fatalf("winning all-history entry must stay open Candidate, got status=%s validTo=%q", got.Status, got.ValidTo)
	}
	if rep.Totals.AppliedClosed != 0 {
		t.Fatalf("all-history closures must not be applied in live settle_v2, got AppliedClosed=%d", rep.Totals.AppliedClosed)
	}
}

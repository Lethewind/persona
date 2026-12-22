package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Settlement regression helpers: all fixtures are synthetic.

func r1TypedSelf(ref, day string, n int, chg bool) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcAssistant, Ref: ref, Day: day, N: n,
		Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfStatement, Chg: chg,
	}
}

func r1CorrectionSelf(ref, day string, n int) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcAssistant, Ref: ref, Day: day, N: n,
		Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfCorrection,
	}
}

func r1SeedC0(day string) entry.Evidence {
	return entry.Evidence{Authority: entry.AuthUserConfirmedSeed, Day: day}
}

func r1ASRSelf(ref, day string, n int) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcRecording, Ref: ref, Day: day, N: n,
		Who: entry.WhoSelf, Role: "user",
		Authority: entry.AuthDirectSelfStatement,
	}
}

// TestCorrectionsSlotScoping locks the cross-slot isolation fix:
// corrections.jsonl is shared by every slot, so a correct event for another
// slot must not inject a candidate here and a coordinate tombstone raised on
// another namespace must not kill this slot's matching line.
func TestCorrectionsSlotScoping(t *testing.T) {
	slot := "self|career.level"
	selfCurrent := Record{
		ID: "case-19-self-current", Slot: slot, Value: "synth-level-b", Kind: entry.KindState,
		Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-19-self", "2026-10-01", 8, false)},
	}
	otherSlotCorrect := CorrectionEvent{
		ID: "case-19-other-correct", At: "2026-12-05T10:00:00Z", Type: CorrectionCorrect,
		Slot: "self|career.role", ValueFP: Fingerprint("self|career.role", "ROLE-OLD"),
		NewValue: "ROLE-X", By: CorrectionByUser,
		Ref: CorrectionRef{Source: entry.SrcAssistant, Ref: "chats/synth-case-19-role-corr", Day: "2026-12-05", N: 1},
	}
	crossNamespaceTomb := CorrectionEvent{
		ID: "case-19-cross-tomb", At: "2026-12-05T11:00:00Z", Type: CorrectionTombstone,
		Slot: "team|career.level", ValueFP: "unrelated-fp", By: CorrectionByTool,
		// Coordinate exactly matches the self current's evidence line.
		Ref: CorrectionRef{Source: entry.SrcAssistant, Ref: "chats/synth-case-19-self", Day: "2026-10-01", N: 8},
	}
	d := Settle(Input{
		Slot: slot, AsOf: "2026-12-05",
		Records:     []Record{selfCurrent},
		Corrections: []CorrectionEvent{otherSlotCorrect, crossNamespaceTomb},
	})
	if len(d.Current) != 1 || d.Current[0].Value != "synth-level-b" {
		t.Fatalf("cross-slot corrections leaked into current: %+v", d.Current)
	}
	for _, cv := range d.Current {
		if cv.Value == "ROLE-X" {
			t.Errorf("other-slot correct candidate injected: %+v", d.Current)
		}
	}
	for _, dp := range d.Disputed {
		if dp.Value == "ROLE-X" {
			t.Errorf("other-slot correct candidate appeared as dispute: %+v", d.Disputed)
		}
	}
	if hasDropped(d, "case-19-self-current", DropTombstone) || len(d.Dropped) != 0 {
		t.Fatalf("cross-namespace coordinate tombstone killed the self record: %+v", d.Dropped)
	}
}

// TestLaterTombstoneBlocksCorrectCandidate verifies that a later
// tombstone targeting the NewValue of an earlier correct event suppresses the
// synthesized C1 candidate (and drops a persisted record of that value).
func TestLaterTombstoneBlocksCorrectCandidate(t *testing.T) {
	slot := "self|loc.city"
	correctCity := CorrectionEvent{
		ID: "case-19-correct-city", At: "2026-12-05T10:00:00Z", Type: CorrectionCorrect, Slot: slot,
		ValueFP: Fingerprint(slot, "CITY-OLD"), NewValue: "CITY-NEW", By: CorrectionByUser,
		Ref: CorrectionRef{Source: entry.SrcAssistant, Ref: "chats/synth-case-19-city-corr", Day: "2026-12-05", N: 10},
	}
	tombNew := CorrectionEvent{
		ID: "case-19-tomb-new", At: "2026-12-06T09:00:00Z", Type: CorrectionTombstone, Slot: slot,
		ValueFP: Fingerprint(slot, "CITY-NEW"), By: CorrectionByUser,
		Ref: CorrectionRef{Source: entry.SrcAssistant, Ref: "chats/synth-case-19-city-tomb", Day: "2026-12-06", N: 1},
	}
	persistedNew := Record{
		ID: "case-19-city-new-rec", Slot: slot, Value: "CITY-NEW", Kind: entry.KindState,
		Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-19-city-new", "2026-12-05", 11, false)},
	}
	d := Settle(Input{
		Slot: slot, AsOf: "2026-12-07",
		Records:     []Record{persistedNew},
		Corrections: []CorrectionEvent{correctCity, tombNew},
	})
	for _, cv := range d.Current {
		if cv.Value == "CITY-NEW" {
			t.Fatalf("later tombstone did not block the earlier correct's new value: %+v", d.Current)
		}
	}
	if !hasDropped(d, "case-19-city-new-rec", DropTombstone) {
		t.Errorf("persisted CITY-NEW record not tombstoned: %+v", d.Dropped)
	}
	if !hasDropped(d, "correction:case-19-correct-city", DropTombstone) {
		t.Errorf("earlier correct candidate not suppressed by later tombstone: %+v", d.Dropped)
	}
}

// TestAsOfFilterBeforeGrouping verifies the ordering fix: a future
// (not yet effective) or expired strong record sharing a value group with a
// live weak C3 row must not contribute its C2/chg/independent evidence to the
// current-as-of group and flip the slot.
func TestAsOfFilterBeforeGrouping(t *testing.T) {
	slot := "self|career.level"
	seed := Record{
		ID: "case-19-asof-seed", Slot: slot, Value: "synth-level-b", Kind: entry.KindState,
		Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-19-seed", "2026-09-01", 1, false)},
	}
	weakASR := Record{
		ID: "case-19-asof-weak", Slot: slot, Value: "synth-level-c", Kind: entry.KindState,
		Evs: []entry.Evidence{r1ASRSelf("recordings/synth-case-19-weak", "2026-12-01", 2)},
	}
	staleStrong := Record{
		ID: "case-19-asof-stale", Slot: slot, Value: "synth-level-c", Kind: entry.KindState,
		// Future effective bound in the first sub-case; expired end in the second.
		Vt:  &entry.ValidTime{F: "2027-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
		Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-19-future", "2026-12-02", 3, true)},
	}
	t.Run("future chg C2 excluded", func(t *testing.T) {
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{seed, weakASR, staleStrong}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-level-b" {
			t.Fatalf("future strong record polluted the current group: %+v", d.Current)
		}
		if len(d.Disputed) != 1 || d.Disputed[0].Value != "synth-level-c" || d.Disputed[0].Reason != "lower_channel" {
			t.Fatalf("synth-level-c should be a pure-C3 lower_channel challenger after time filter: %+v", d.Disputed)
		}
	})
	t.Run("expired chg C2 excluded", func(t *testing.T) {
		staleStrong.Vt = &entry.ValidTime{F: "2025-01", T: "2026-06", P: entry.VTPrecMonth, B: entry.VTBasisStated}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{seed, weakASR, staleStrong}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-level-b" {
			t.Fatalf("expired strong record polluted the current group: %+v", d.Current)
		}
		if len(d.Disputed) != 1 || d.Disputed[0].Reason != "lower_channel" {
			t.Fatalf("expired strong row should be filtered before grouping: %+v", d.Disputed)
		}
	})
}

// TestChannelOrderVsFuse locks the relationship between channel order and the
// single-slot fuse: pure C3/C4 is always blocked; a later-effective
// fuse-qualified challenger may succeed even against a C0 incumbent; a
// same-period C1 may correct C0; a same-period lower-tier C2+chg against C0 is
// still blocked.
func TestChannelOrderVsFuse(t *testing.T) {
	slot := "self|career.level"

	t.Run("later C1 corrects C0 seed", func(t *testing.T) {
		c0 := Record{ID: "case-20-c0-old", Slot: slot, Value: "synth-level-a", Kind: entry.KindState, Evs: []entry.Evidence{r1SeedC0("2026-09-01")}}
		c1 := Record{ID: "case-20-c1-new", Slot: slot, Value: "synth-level-c", Kind: entry.KindState, Evs: []entry.Evidence{r1CorrectionSelf("chats/synth-case-20-c1", "2026-12-05", 4)}}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{c0, c1}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-level-c" {
			t.Fatalf("later C1 must flip C0: %+v", d.Current)
		}
		if !hasClosed(d, "case-20-c0-old", "2026-12-05") {
			t.Fatalf("C0 interval closure missing: %+v", d.Closed)
		}
	})

	t.Run("same-period C1 corrects C0", func(t *testing.T) {
		c0 := Record{ID: "case-20-c0-same", Slot: slot, Value: "synth-level-a", Kind: entry.KindState, Evs: []entry.Evidence{r1SeedC0("2026-12-01")}}
		c1 := Record{ID: "case-20-c1-same", Slot: slot, Value: "synth-level-c", Kind: entry.KindState, Evs: []entry.Evidence{r1CorrectionSelf("chats/synth-case-20-c1-same", "2026-12-01", 4)}}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{c0, c1}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-level-c" {
			t.Fatalf("same-period C1 correction must override C0: %+v", d.Current)
		}
		if !hasClosed(d, "case-20-c0-same", "2026-12-01") {
			t.Fatalf("closure = %+v", d.Closed)
		}
	})

	t.Run("later C2 chg succeeds C0", func(t *testing.T) {
		c0 := Record{ID: "case-20-c0-early", Slot: slot, Value: "synth-level-a", Kind: entry.KindState, Evs: []entry.Evidence{r1SeedC0("2026-09-01")}}
		c2 := Record{
			ID: "case-20-c2-chg-later", Slot: slot, Value: "synth-level-c", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-20-c2chg", "2026-12-01", 5, true)},
		}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{c0, c2}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-level-c" {
			t.Fatalf("later C2+chg must succeed C0 by valid time: %+v", d.Current)
		}
		if !hasClosed(d, "case-20-c0-early", "2026-12-01") {
			t.Fatalf("closure = %+v", d.Closed)
		}
	})

	t.Run("later dual independent C2 succeeds C0", func(t *testing.T) {
		c0 := Record{ID: "case-20-c0-dual", Slot: slot, Value: "synth-level-a", Kind: entry.KindState, Evs: []entry.Evidence{r1SeedC0("2026-09-01")}}
		a := Record{ID: "case-20-dual-a", Slot: slot, Value: "synth-level-c", Kind: entry.KindState, Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-20-dual-a", "2026-11-10", 1, false)}}
		b := Record{ID: "case-20-dual-b", Slot: slot, Value: "synth-level-c", Kind: entry.KindState, Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-20-dual-b", "2026-11-11", 2, false)}}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{c0, a, b}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-level-c" {
			t.Fatalf("dual independent C2 later must flip C0: %+v", d.Current)
		}
		if !hasClosed(d, "case-20-c0-dual", "2026-11-10") {
			t.Fatalf("closure = %+v", d.Closed)
		}
	})

	t.Run("same-period C2 chg blocked by C0", func(t *testing.T) {
		c0 := Record{ID: "case-20-c0-same2", Slot: slot, Value: "synth-level-a", Kind: entry.KindState, Evs: []entry.Evidence{r1SeedC0("2026-12-01")}}
		c2 := Record{
			ID: "case-20-c2-chg-same", Slot: slot, Value: "synth-level-c", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-20-c2same", "2026-12-01", 5, true)},
		}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{c0, c2}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-level-a" {
			t.Fatalf("same-period lower-tier C2 must not close C0: %+v", d.Current)
		}
		if len(d.Closed) != 0 {
			t.Fatalf("no closure expected: %+v", d.Closed)
		}
		if len(d.Disputed) != 1 || d.Disputed[0].Reason != "lower_channel" {
			t.Fatalf("expected lower_channel dispute: %+v", d.Disputed)
		}
	})

	t.Run("pure C3 never flips C0", func(t *testing.T) {
		c0 := Record{ID: "case-20-c0-asr", Slot: slot, Value: "synth-level-a", Kind: entry.KindState, Evs: []entry.Evidence{r1SeedC0("2026-09-01")}}
		c3 := Record{ID: "case-20-c3", Slot: slot, Value: "synth-level-c", Kind: entry.KindState, Evs: []entry.Evidence{r1ASRSelf("recordings/synth-case-20-c3", "2026-12-01", 2)}}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{c0, c3}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-level-a" {
			t.Fatalf("C3 must never close C0: %+v", d.Current)
		}
		if len(d.Disputed) != 1 || d.Disputed[0].Channel != entry.ChannelASR {
			t.Fatalf("expected ASR dispute: %+v", d.Disputed)
		}
	})
}

// TestWindowKeyIncludesDay verifies the window key includes the
// evidence day: the same long-lived chat Ref across days holds normal
// evolution records and must not be folded as one in-window recast chain.
func TestWindowKeyIncludesDay(t *testing.T) {
	slot := "self|career.role"
	old := Record{
		ID: "case-21-old", Slot: slot, Value: "synth-role-a",
		Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-21-long", "2025-10-15", 3, false)},
	}
	new := Record{
		ID: "case-21-new", Slot: slot, Value: "synth-role-b",
		Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-21-long", "2026-01-20", 5, false)},
	}
	collapsed := collapseWindowRecasts([]Record{old, new})
	if len(collapsed) != 2 {
		t.Fatalf("cross-day same-ref records must both survive collapse, got %d: %+v", len(collapsed), collapsed)
	}

	// With a change cue on the later record the normal fuse flips and the old
	// record is closed — proving the early record reached adjudication instead
	// of being silently swallowed by the window fold.
	new.Evs[0].Chg = true
	new.Vt = &entry.ValidTime{F: "2026-01-20", P: entry.VTPrecDay, B: entry.VTBasisStated}
	d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{old, new}})
	if len(d.Current) != 1 || d.Current[0].Value != "synth-role-b" {
		t.Fatalf("cross-day evolution settlement current = %+v", d.Current)
	}
	if !hasClosed(d, "case-21-old", "2026-01-20") {
		t.Fatalf("early cross-day record must be closed via adjudication, got %+v", d.Closed)
	}
}

// TestLifecycleGateInAdjudicate verifies CanSucceed is wired into
// the single-slot fold: event/plan incumbents are never closed, and a trait
// without a change cue coexists as a lifecycle-refused challenger; a trait with
// a change cue does succeed.
func TestLifecycleGateInAdjudicate(t *testing.T) {
	slot := "self|work.primary_project"

	t.Run("event incumbent never closed", func(t *testing.T) {
		evCur := Record{ID: "case-22-event", Slot: slot, Value: "synth-event", Kind: entry.KindEvent,
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-event", "2026-09-01", 1, false)}}
		evChal := Record{ID: "case-22-event-chal", Slot: slot, Value: "synth-event-2", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-event-chal", "2026-12-01", 2, true)}}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{evCur, evChal}})
		if len(d.Closed) != 0 {
			t.Fatalf("event interval must never be closed: %+v", d.Closed)
		}
		if len(d.Current) != 1 || d.Current[0].Value != "synth-event" {
			t.Fatalf("event must remain current: %+v", d.Current)
		}
		if len(d.Disputed) != 1 || d.Disputed[0].Reason != "lifecycle_policy" {
			t.Fatalf("challenger should be lifecycle_policy disputed: %+v", d.Disputed)
		}
	})

	t.Run("plan incumbent never closed before deadline", func(t *testing.T) {
		planCur := Record{ID: "case-22-plan", Slot: slot, Value: "synth-plan", Kind: entry.KindPlan,
			Vt:  &entry.ValidTime{F: "2026-01", T: "2027-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-plan", "2026-01-10", 1, false)}}
		planChal := Record{ID: "case-22-plan-chal", Slot: slot, Value: "synth-plan-2", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-plan-chal", "2026-12-01", 2, true)}}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{planCur, planChal}})
		if len(d.Closed) != 0 {
			t.Fatalf("plan interval must not be closed by Succeed: %+v", d.Closed)
		}
		if len(d.Current) != 1 || d.Current[0].Value != "synth-plan" {
			t.Fatalf("live plan must remain current: %+v", d.Current)
		}
		if len(d.Disputed) != 1 || d.Disputed[0].Reason != "lifecycle_policy" {
			t.Fatalf("expected lifecycle_policy dispute: %+v", d.Disputed)
		}
	})

	t.Run("trait without chg coexists, no closure", func(t *testing.T) {
		traitCur := Record{ID: "case-22-trait", Slot: slot, Value: "synth-trait-a", Kind: entry.KindTrait,
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-trait-a", "2026-09-01", 1, false)}}
		b1 := Record{ID: "case-22-trait-b1", Slot: slot, Value: "synth-trait-b", Kind: entry.KindTrait,
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-trait-b1", "2026-11-10", 1, false)}}
		b2 := Record{ID: "case-22-trait-b2", Slot: slot, Value: "synth-trait-b", Kind: entry.KindTrait,
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-trait-b2", "2026-11-11", 2, false)}}
		// The challenger passes fuse condition ④ (two independent C2 rows) but
		// carries no change cue: trait policy says coexist.
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{traitCur, b1, b2}})
		if len(d.Closed) != 0 {
			t.Fatalf("trait without chg must not close the old interval: %+v", d.Closed)
		}
		if len(d.Current) != 1 || d.Current[0].Value != "synth-trait-a" {
			t.Fatalf("old trait must remain current: %+v", d.Current)
		}
		if len(d.Disputed) != 1 || d.Disputed[0].Reason != "lifecycle_policy" {
			t.Fatalf("expected lifecycle_policy coexistence dispute: %+v", d.Disputed)
		}
	})

	t.Run("trait with chg succeeds and closes", func(t *testing.T) {
		traitCur := Record{ID: "case-22-trait-chg-old", Slot: slot, Value: "synth-trait-a", Kind: entry.KindTrait,
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-trait-a2", "2026-09-01", 1, false)}}
		traitChg := Record{ID: "case-22-trait-chg-new", Slot: slot, Value: "synth-trait-c", Kind: entry.KindTrait,
			Vt:  &entry.ValidTime{F: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-22-trait-c", "2026-12-01", 3, true)}}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{traitCur, traitChg}})
		if len(d.Current) != 1 || d.Current[0].Value != "synth-trait-c" {
			t.Fatalf("chg trait should succeed: %+v", d.Current)
		}
		if !hasClosed(d, "case-22-trait-chg-old", "2026-12-01") {
			t.Fatalf("chg trait closure missing: %+v", d.Closed)
		}
	})
}

// TestAliasTombstoneFingerprint verifies that a fingerprint tombstone written
// under the canonical alias target also hits a record whose raw value is the
// alias surface form.
func TestAliasTombstoneFingerprint(t *testing.T) {
	slot := "self|loc.city"
	aliases := map[string]string{"synth-alias-city": "Synth Canonical City"}
	tomb := CorrectionEvent{
		ID: "case-23-alias-tomb", At: "2026-12-05", Type: CorrectionTombstone, Slot: slot,
		ValueFP: Fingerprint(slot, "Synth Canonical City"), By: CorrectionByUser,
		Ref: CorrectionRef{Ref: "chats/synth-case-23-mark", Day: "2026-12-05", N: 1},
	}
	rec := Record{
		ID: "case-23-alias-rec", Slot: slot, Value: "synth-alias-city", Kind: entry.KindState,
		Evs: []entry.Evidence{r1TypedSelf("chats/synth-case-23-line", "2026-12-01", 2, false)},
	}
	d := Settle(Input{
		Slot: slot, AsOf: "2026-12-05",
		Records: []Record{rec}, Corrections: []CorrectionEvent{tomb}, EntityAliases: aliases,
	})
	if !hasDropped(d, "case-23-alias-rec", DropTombstone) {
		t.Fatalf("alias surface value must hit the canonical fingerprint tombstone: %+v", d.Dropped)
	}
}

// TestBiTemporalOrderingRetroactiveAndHistoricalIntervals verifies that live
// single-slot adjudication orders records by max(valid_from, observed_day) with
// effective valid-from tie-breaking:
//   - a newer user confirmation or correction carrying a retroactive/historical
//     valid_from beats an older assertion instead of being time-warped behind it;
//   - fuse guards still hold for untagged lower-channel challengers;
//   - forward-scheduled valid_from bounds still take effect at their boundary;
//   - same-day retrospective records still order by valid_from ascending;
//   - ended historical review intervals stay excluded at today while resolving
//     normally at past AsOf points.
func TestBiTemporalOrderingRetroactiveAndHistoricalIntervals(t *testing.T) {
	slot := "self|career.employer"

	t.Run("newer confirm with retroactive valid_from beats older confirm", func(t *testing.T) {
		oldSeed := Record{
			ID: "synth-bt-old-c0", Slot: slot, Value: "Northwind Orchard", Kind: entry.KindState,
			Evs: []entry.Evidence{r1SeedC0("2026-11-03")},
		}
		newSeed := Record{
			ID: "synth-bt-new-c0", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2024-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1SeedC0("2026-12-05")},
		}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-14", Records: []Record{oldSeed, newSeed}})
		if len(d.Current) != 1 || d.Current[0].RecordID != newSeed.ID || d.Current[0].Value != "Sunridge Nursery" {
			t.Fatalf("current = %+v, want %s (Sunridge Nursery)", d.Current, newSeed.ID)
		}
		if !hasClosed(d, oldSeed.ID, "2024-06") || len(d.Closed) != 1 {
			t.Fatalf("closed = %+v, want only %s closed at 2024-06", d.Closed, oldSeed.ID)
		}
		if len(d.Disputed) != 0 {
			t.Fatalf("unexpected disputes: %+v", d.Disputed)
		}
	})

	t.Run("newer C1 correction with retroactive valid_from beats older C0 confirm", func(t *testing.T) {
		oldSeed := Record{
			ID: "synth-bt-old-seed", Slot: slot, Value: "Northwind Orchard", Kind: entry.KindState,
			Evs: []entry.Evidence{r1SeedC0("2026-11-03")},
		}
		corr := Record{
			ID: "synth-bt-new-c1", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2024-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1CorrectionSelf("chats/synth-bt-c1", "2026-12-05", 2)},
		}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-14", Records: []Record{oldSeed, corr}})
		if len(d.Current) != 1 || d.Current[0].RecordID != corr.ID || d.Current[0].Value != "Sunridge Nursery" {
			t.Fatalf("current = %+v, want %s", d.Current, corr.ID)
		}
		if !hasClosed(d, oldSeed.ID, "2024-06") || len(d.Closed) != 1 {
			t.Fatalf("closed = %+v, want only %s", d.Closed, oldSeed.ID)
		}
	})

	t.Run("newer lone C2 without change cue remains blocked by fuse", func(t *testing.T) {
		oldSeed := Record{
			ID: "synth-bt-fuse-old", Slot: slot, Value: "Northwind Orchard", Kind: entry.KindState,
			Evs: []entry.Evidence{r1SeedC0("2026-11-03")},
		}
		loneC2 := Record{
			ID: "synth-bt-fuse-c2", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2024-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-bt-c2", "2026-12-05", 1, false)},
		}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-14", Records: []Record{oldSeed, loneC2}})
		if len(d.Current) != 1 || d.Current[0].RecordID != oldSeed.ID {
			t.Fatalf("lone C2 must not flip C0: current=%+v", d.Current)
		}
		if len(d.Closed) != 0 {
			t.Fatalf("expected no closures: %+v", d.Closed)
		}
		if len(d.Disputed) != 1 || d.Disputed[0].Reason != "fuse_not_met" {
			t.Fatalf("expected fuse_not_met dispute: %+v", d.Disputed)
		}
	})

	t.Run("forward-scheduled valid_from takes effect on boundary and succeeds interim record", func(t *testing.T) {
		scheduled := Record{
			ID: "synth-bt-scheduled", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-bt-sched", "2026-11-01", 1, true)},
		}
		interim := Record{
			ID: "synth-bt-interim", Slot: slot, Value: "Northwind Orchard", Kind: entry.KindState,
			Evs: []entry.Evidence{r1SeedC0("2026-11-15")},
		}
		before := Settle(Input{Slot: slot, AsOf: "2026-11-20", Records: []Record{scheduled, interim}})
		if len(before.Current) != 1 || before.Current[0].RecordID != interim.ID {
			t.Fatalf("before scheduled boundary current = %+v, want %s", before.Current, interim.ID)
		}
		after := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{scheduled, interim}})
		if len(after.Current) != 1 || after.Current[0].RecordID != scheduled.ID {
			t.Fatalf("after scheduled boundary current = %+v, want %s", after.Current, scheduled.ID)
		}
		if !hasClosed(after, interim.ID, "2026-12-01") {
			t.Fatalf("after scheduled boundary closed = %+v, want %s at 2026-12-01", after.Closed, interim.ID)
		}
	})

	t.Run("same-day retrospective records order by valid_from ascending", func(t *testing.T) {
		earlier := Record{
			ID: "synth-bt-same-early", Slot: slot, Value: "Zeta Foundry", Kind: entry.KindState,
			Vt: &entry.ValidTime{F: "2022-01", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{{
				Source: "seed", Ref: "seed/synth-archive/same-early", Day: "2026-12-05",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed,
			}},
		}
		later := Record{
			ID: "synth-bt-same-late", Slot: slot, Value: "Alpha Workshop", Kind: entry.KindState,
			Vt: &entry.ValidTime{F: "2025-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{{
				Source: "seed", Ref: "seed/synth-archive/same-late", Day: "2026-12-05",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed,
			}},
		}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-14", Records: []Record{later, earlier}})
		if len(d.Current) != 1 || d.Current[0].RecordID != later.ID || d.Current[0].Value != "Alpha Workshop" {
			t.Fatalf("same-day retrospective current = %+v, want %s (Alpha Workshop)", d.Current, later.ID)
		}
		if !hasClosed(d, earlier.ID, "2025-06") {
			t.Fatalf("same-day retrospective closed = %+v, want %s at 2025-06", d.Closed, earlier.ID)
		}
	})

	t.Run("ended historical review does not overwrite current and resolves at past AsOf", func(t *testing.T) {
		current := Record{
			ID: "synth-bt-cur", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2026-03", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1TypedSelf("chats/synth-bt-cur", "2026-03-02", 1, false)},
		}
		pastReview := Record{
			ID: "synth-bt-past", Slot: slot, Value: "Cedar Mill", Kind: entry.KindState,
			Vt:  &entry.ValidTime{F: "2021-01", T: "2026-03", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{r1SeedC0("2026-12-05")},
		}
		nowDec := Settle(Input{Slot: slot, AsOf: "2026-12-14", Records: []Record{current, pastReview}})
		if len(nowDec.Current) != 1 || nowDec.Current[0].RecordID != current.ID {
			t.Fatalf("today current = %+v, want %s", nowDec.Current, current.ID)
		}
		if len(nowDec.Closed) != 0 || len(nowDec.Disputed) != 0 {
			t.Fatalf("ended historical review must not close or dispute current: closed=%+v disputed=%+v", nowDec.Closed, nowDec.Disputed)
		}
		pastDec := Settle(Input{Slot: slot, AsOf: "2024-06-01", Records: []Record{current, pastReview}})
		if len(pastDec.Current) != 1 || pastDec.Current[0].RecordID != pastReview.ID {
			t.Fatalf("past AsOf current = %+v, want %s", pastDec.Current, pastReview.ID)
		}
	})

	t.Run("non-date valid_from string is ignored by recordValidFrom", func(t *testing.T) {
		rec := Record{
			ID: "synth-bt-bad-vt", Slot: slot, Value: "Sunridge Nursery",
			Vt:  &entry.ValidTime{F: "ongoing"},
			Evs: []entry.Evidence{r1SeedC0("2026-12-05")},
		}
		if got := recordValidFrom(rec); got != "" {
			t.Fatalf("recordValidFrom(ongoing) = %q, want empty", got)
		}
		if got := recordStart(rec); got != "2026-12-05" {
			t.Fatalf("recordStart(ongoing) = %q, want 2026-12-05", got)
		}
		grp := newGroup("sunridge nursery", "Sunridge Nursery", rec)
		if got := grp.successionStart(); got != "2026-12-05" {
			t.Fatalf("successionStart(ongoing) = %q, want 2026-12-05", got)
		}
	})

	t.Run("mixed precision evidence day, calendar bounds, and invalid valid_from do not leak", func(t *testing.T) {
		for _, valid := range []string{"2026", "2026-01", "2026-12", "2026-12-05", "2026-12-05T08:00:00Z", "2026-12-05 08:00:00"} {
			if !isDateBoundKey(valid) {
				t.Fatalf("isDateBoundKey(%q) = false, want true", valid)
			}
		}
		for _, invalid := range []string{"", "ongoing", "unknown", "2026-00", "2026-13", "2026-01-00", "2026-01-32", "2026-13-01", "2026-12-05xyz"} {
			if isDateBoundKey(invalid) {
				t.Fatalf("isDateBoundKey(%q) = true, want false", invalid)
			}
		}

		monthEv := Record{
			ID: "synth-bt-month-ev", Slot: slot, Value: "Northwind Orchard", Kind: entry.KindState,
			Evs: []entry.Evidence{{
				Source: "seed", Ref: "seed/synth-archive/month-ev", Day: "2026-01",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed,
			}},
		}
		monthVt := Record{
			ID: "synth-bt-month-vt", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Vt: &entry.ValidTime{F: "2026-01", P: entry.VTPrecMonth, B: entry.VTBasisStated},
			Evs: []entry.Evidence{{
				Source: "seed", Ref: "seed/synth-archive/month-vt", Day: "2026-01",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed,
			}},
		}
		if got := recordObservedDay(monthEv); got != "2026-01-01" {
			t.Fatalf("recordObservedDay(2026-01) = %q, want 2026-01-01", got)
		}
		if got := recordStart(monthEv); got != "2026-01-01" {
			t.Fatalf("recordStart(monthEv) = %q, want 2026-01-01", got)
		}
		if got := recordStart(monthVt); got != "2026-01-01" {
			t.Fatalf("recordStart(monthVt) = %q, want 2026-01-01", got)
		}

		mixedBadDay := Record{
			ID: "synth-bt-mixed-bad-day", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Evs: []entry.Evidence{
				{Source: "seed", Ref: "seed/synth-archive/bad", Day: "unknown", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed},
				{Source: "seed", Ref: "seed/synth-archive/good", Day: "2026-12-05", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed},
			},
		}
		if got := recordObservedDay(mixedBadDay); got != "2026-12-05" {
			t.Fatalf("recordObservedDay(unknown + 2026-12-05) = %q, want 2026-12-05", got)
		}
		onlyBadDay := Record{
			ID: "synth-bt-only-bad-day", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Evs: []entry.Evidence{
				{Source: "seed", Ref: "seed/synth-archive/bad1", Day: "unknown", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed},
				{Source: "seed", Ref: "seed/synth-archive/bad2", Day: "2026-13-01", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed},
			},
		}
		if got := recordObservedDay(onlyBadDay); got != "" {
			t.Fatalf("recordObservedDay(invalid only) = %q, want empty", got)
		}

		oldRec := Record{
			ID: "synth-bt-badvt-old", Slot: slot, Value: "Northwind Orchard", Kind: entry.KindState,
			Evs: []entry.Evidence{{
				Source: "seed", Ref: "seed/synth-archive/badvt-old", Day: "2026-11-03",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed,
			}},
		}
		// Out-of-range calendar Vt.F ("1999-13") passes Valid lexicographically
		// against 2026-12-14, so successionStart must reject it and fall back to
		// the winner's valid observed day rather than leaking it into Closed.ValidTo.
		newBadVt := Record{
			ID: "synth-bt-badvt-new", Slot: slot, Value: "Sunridge Nursery", Kind: entry.KindState,
			Vt: &entry.ValidTime{F: "1999-13"},
			Evs: []entry.Evidence{{
				Source: "seed", Ref: "seed/synth-archive/badvt-new", Day: "2026-12-05",
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed,
			}},
		}
		d := Settle(Input{Slot: slot, AsOf: "2026-12-14", Records: []Record{oldRec, newBadVt}})
		if len(d.Current) != 1 || d.Current[0].RecordID != newBadVt.ID {
			t.Fatalf("current = %+v, want %s", d.Current, newBadVt.ID)
		}
		if !hasClosed(d, oldRec.ID, "2026-12-05") || len(d.Closed) != 1 {
			t.Fatalf("closed = %+v, want %s closed at 2026-12-05 (not invalid Vt.F)", d.Closed, oldRec.ID)
		}
	})

	t.Run("same-day C1 correction with historical valid_from beats same-day C0 regardless of lexical order", func(t *testing.T) {
		pairs := []struct {
			name    string
			c0Value string
			c1Value string
		}{
			{"c1 lexically smaller than c0", "Zeta Orchard", "Alpha Nursery"},
			{"c1 lexically larger than c0", "Alpha Orchard", "Zeta Nursery"},
		}
		for _, tc := range pairs {
			t.Run(tc.name, func(t *testing.T) {
				c0 := Record{
					ID: "synth-bt-sameday-c0", Slot: slot, Value: tc.c0Value, Kind: entry.KindState,
					Evs: []entry.Evidence{{
						Source: "seed", Ref: "seed/synth-archive/sameday-c0", Day: "2026-12-05",
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed,
					}},
				}
				c1 := Record{
					ID: "synth-bt-sameday-c1", Slot: slot, Value: tc.c1Value, Kind: entry.KindState,
					Vt:  &entry.ValidTime{F: "2024-06", P: entry.VTPrecMonth, B: entry.VTBasisStated},
					Evs: []entry.Evidence{r1CorrectionSelf("chats/synth-bt-sameday-c1", "2026-12-05", 2)},
				}
				for _, recs := range [][]Record{{c0, c1}, {c1, c0}} {
					d := Settle(Input{Slot: slot, AsOf: "2026-12-14", Records: recs})
					if len(d.Current) != 1 || d.Current[0].RecordID != c1.ID || d.Current[0].Value != tc.c1Value {
						t.Fatalf("same-day C1 current = %+v, want %s (%s)", d.Current, c1.ID, tc.c1Value)
					}
					if !hasClosed(d, c0.ID, "2024-06") || len(d.Closed) != 1 {
						t.Fatalf("same-day C1 closed = %+v, want %s at 2024-06", d.Closed, c0.ID)
					}
					if len(d.Disputed) != 0 {
						t.Fatalf("unexpected disputes: %+v", d.Disputed)
					}
				}
			})
		}
	})
}

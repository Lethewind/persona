package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestFuseConditionC0ConfirmFlips locks fuse condition ①: one C0 confirm row
// (here an ask-card answer source S2) fills and flips even an established C2
// current, closing the old interval at the challenger's claim day.
func TestFuseConditionC0ConfirmFlips(t *testing.T) {
	slot := "self|career.level"
	old := Record{
		ID: "c0-old", Slot: slot, Value: "synth-level-b", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-c0-old", Day: "2026-10-01", N: 8, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}},
	}
	c0 := Record{
		ID: "c0-ask-answer", Slot: slot, Value: "synth-level-d", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcAsk, Ref: "asks/synth-c0-answer", Day: "2026-12-03", N: 1, Who: entry.WhoSelf, Role: "user"}},
	}
	if ch := ChannelOf(c0.Evs[0], entry.UnitMeta{}); ch != entry.ChannelConfirm {
		t.Fatalf("ask-card row channel = %q, want confirm", ch)
	}
	d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{old, c0}})
	if len(d.Current) != 1 || d.Current[0].Value != "synth-level-d" || !d.Current[0].Confirmed {
		t.Fatalf("C0 flip current = %+v, want confirmed synth-level-d", d.Current)
	}
	if !hasClosed(d, "c0-old", "2026-12-03") {
		t.Fatalf("C0 flip closure = %+v, want c0-old -> 2026-12-03", d.Closed)
	}
	if len(d.Disputed) != 0 {
		t.Fatalf("C0 winner must not leave disputes: %+v", d.Disputed)
	}
}

// TestEmptyCoreSlotFillMatrix locks the empty-core-slot fill rules:
// C0/C1/C2 single rows fill as confirmed; a single C3 row is a SingleASR
// candidate (Confirmed=false) and never reaches the self card; a C4 row does
// not fill (low_channel); a single unc=true C3 row is rejected (uncertain).
func TestEmptyCoreSlotFillMatrix(t *testing.T) {
	slot := "self|loc.city"
	cases := []struct {
		name          string
		rec           Record
		wantCurrent   string // "" means no Current entry
		wantConfirmed bool
		wantSingleASR bool
		wantDrop      DropReason // "" means no drop
	}{
		{
			name: "C2 typed fills confirmed",
			rec: Record{ID: "fill-c2", Slot: slot, Value: "synth-city-c2",
				Evs: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-fill-c2", Day: "2026-12-01", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}}},
			wantCurrent: "synth-city-c2", wantConfirmed: true,
		},
		{
			name: "C1 correction fills confirmed",
			rec: Record{ID: "fill-c1", Slot: slot, Value: "synth-city-c1",
				Evs: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-fill-c1", Day: "2026-12-01", N: 2, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection}}},
			wantCurrent: "synth-city-c1", wantConfirmed: true,
		},
		{
			name: "C0 seed authority fills confirmed",
			rec: Record{ID: "fill-c0", Slot: slot, Value: "synth-city-c0",
				Evs: []entry.Evidence{{Authority: entry.AuthUserConfirmedSeed, Day: "2026-12-01"}}},
			wantCurrent: "synth-city-c0", wantConfirmed: true,
		},
		{
			name: "C3 single is candidate only with SingleASR",
			rec: Record{ID: "fill-c3", Slot: slot, Value: "synth-city-c3",
				Evs: []entry.Evidence{{Source: entry.SrcRecording, Ref: "recordings/synth-fill-c3", Day: "2026-12-01", N: 3, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}}},
			wantCurrent: "synth-city-c3", wantConfirmed: false, wantSingleASR: true,
		},
		{
			name: "C4 derived does not fill -> low_channel",
			rec: Record{ID: "fill-c4", Slot: slot, Value: "synth-city-c4",
				Evs: []entry.Evidence{{Source: entry.SrcKB, Ref: "topics/synth-fill-c4", Day: "2026-12-01", N: 1}}},
			wantDrop: DropLowChannel,
		},
		{
			name: "single unc C3 rejected -> uncertain",
			rec: Record{ID: "fill-unc", Slot: slot, Value: "synth-city-unc",
				Evs: []entry.Evidence{{Source: entry.SrcRecording, Ref: "recordings/synth-fill-unc", Day: "2026-12-01", N: 4, Who: entry.WhoSelf, Role: "user", Unc: true}}},
			wantDrop: DropUncertain,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{tc.rec}})
			if tc.wantCurrent == "" {
				if len(d.Current) != 0 {
					t.Fatalf("expected no current, got %+v", d.Current)
				}
			} else {
				if len(d.Current) != 1 {
					t.Fatalf("current = %+v, want exactly one", d.Current)
				}
				cv := d.Current[0]
				if cv.Value != tc.wantCurrent {
					t.Errorf("current value = %q, want %q", cv.Value, tc.wantCurrent)
				}
				if cv.Confirmed != tc.wantConfirmed {
					t.Errorf("confirmed = %v, want %v", cv.Confirmed, tc.wantConfirmed)
				}
				if cv.SingleASR != tc.wantSingleASR {
					t.Errorf("single_asr = %v, want %v", cv.SingleASR, tc.wantSingleASR)
				}
			}
			if tc.wantDrop != "" {
				if !hasDropped(d, tc.rec.ID, tc.wantDrop) {
					t.Errorf("expected drop %s/%s, got dropped=%+v disputed=%+v current=%+v", tc.rec.ID, tc.wantDrop, d.Dropped, d.Disputed, d.Current)
				}
			} else if len(d.Dropped) != 0 {
				t.Errorf("unexpected drops: %+v", d.Dropped)
			}
		})
	}
}

// TestOffTableSlotNoFuseProtection verifies that attributes not
// in the 15-row table are generic multi-value slots: a single C3 row is accepted
// as a (marked) current value and distinct values coexist without the core fuse.
func TestOffTableSlotNoFuseProtection(t *testing.T) {
	slot := "custom.synth_attr"
	recs := []Record{
		{ID: "off-1", Slot: slot, Value: "synth-v1", Evs: []entry.Evidence{{Source: entry.SrcRecording, Ref: "recordings/synth-off-1", Day: "2026-12-01", N: 1, Who: entry.WhoSelf, Role: "user"}}},
		{ID: "off-2", Slot: slot, Value: "synth-v2", Evs: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-off-2", Day: "2026-12-02", N: 2, Who: entry.WhoSelf, Role: "user"}}},
	}
	d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: recs})
	if len(d.Current) != 2 {
		t.Fatalf("off-table multi slot should coexist both values: %+v", d.Current)
	}
	if len(d.Closed) != 0 {
		t.Errorf("off-table slot must not produce fuse closures: %+v", d.Closed)
	}
}

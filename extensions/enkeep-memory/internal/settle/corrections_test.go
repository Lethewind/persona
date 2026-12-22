package settle

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestCorrectionsCodecRoundTrip loads the synthetic valid.jsonl fixture,
// decodes it, re-encodes every event and decodes again: the event set survives
// a JSONL round trip and EncodeCorrection output is stable per event.
func TestCorrectionsCodecRoundTrip(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "corrections", "valid.jsonl"))
	if err != nil {
		t.Fatalf("read valid.jsonl: %v", err)
	}
	events, issues := DecodeCorrections(bytes.NewReader(raw))
	if len(issues) != 0 {
		t.Fatalf("valid fixture produced issues: %+v", issues)
	}
	if len(events) != 3 {
		t.Fatalf("decoded events = %d, want 3", len(events))
	}
	wantTypes := []CorrectionType{CorrectionCorrect, CorrectionTombstone, CorrectionUntombstone}
	for i, want := range wantTypes {
		if events[i].Type != want {
			t.Errorf("event %d type = %q, want %q", i, events[i].Type, want)
		}
		if reason := ValidateCorrection(events[i]); reason != "" {
			t.Errorf("event %s invalid: %s", events[i].ID, reason)
		}
	}

	// Encode → decode round trip preserves every field.
	var buf bytes.Buffer
	if err := EncodeCorrections(&buf, events); err != nil {
		t.Fatalf("encode: %v", err)
	}
	again, issues := DecodeCorrections(&buf)
	if len(issues) != 0 {
		t.Fatalf("re-decode issues: %+v", issues)
	}
	if len(again) != len(events) {
		t.Fatalf("round-trip events = %d, want %d", len(again), len(events))
	}
	for i := range events {
		if events[i] != again[i] {
			t.Errorf("round-trip event %d mismatch:\n first=%+v\n again=%+v", i, events[i], again[i])
		}
	}

	// Encoding the same event twice yields identical bytes (deterministic).
	var b1, b2 bytes.Buffer
	if err := EncodeCorrection(&b1, events[0]); err != nil {
		t.Fatal(err)
	}
	if err := EncodeCorrection(&b2, events[0]); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1.Bytes(), b2.Bytes()) {
		t.Error("EncodeCorrection not deterministic")
	}
	if !strings.HasSuffix(b1.String(), "\n") {
		t.Error("EncodeCorrection must emit one JSONL line terminated by newline")
	}
}

// TestCorrectionsMalformedLinesIsolated verifies tolerant decoding: blank lines
// are skipped, bad JSON / bad enum / missing required field / over-long quote
// are reported with 1-based line numbers and skipped, while the valid lines
// still decode.
func TestCorrectionsMalformedLinesIsolated(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "corrections", "malformed.jsonl"))
	if err != nil {
		t.Fatalf("read malformed.jsonl: %v", err)
	}
	events, issues := DecodeCorrections(bytes.NewReader(raw))
	if len(events) != 2 {
		t.Fatalf("valid events decoded = %d, want 2: %+v", len(events), events)
	}
	if events[0].ID != "corr-malformed-ok-1" || events[1].ID != "corr-malformed-ok-2" {
		t.Errorf("decoded valid ids = %q, %q", events[0].ID, events[1].ID)
	}
	// File line layout: 1 blank, 2 valid ok-1, 3 blank, 4 bad JSON,
	// 5 bad enum type, 6 missing id, 7 over-long quote, 8 valid ok-2.
	wantLines := map[int]bool{4: true, 5: true, 6: true, 7: true}
	if len(issues) != len(wantLines) {
		t.Fatalf("issues = %+v, want lines 3,4,5,6", issues)
	}
	for _, iss := range issues {
		if !wantLines[iss.Line] {
			t.Errorf("unexpected issue line %d: %s", iss.Line, iss.Reason)
		}
		if iss.Reason == "" {
			t.Errorf("issue at line %d has empty reason", iss.Line)
		}
	}
}

// TestValidateCorrectionQuoteLimit checks the ≤120 rune quote rule directly,
// including multibyte rune counting.
func TestValidateCorrectionQuoteLimit(t *testing.T) {
	base := CorrectionEvent{
		ID: "c1", At: "2026-12-05", Type: CorrectionTombstone, Slot: "self|loc.city", By: CorrectionByUser,
		Ref: CorrectionRef{Ref: "chats/synth-x", Day: "2026-12-05"},
	}
	ok := base
	ok.Quote = strings.Repeat("甲", 120)
	if reason := ValidateCorrection(ok); reason != "" {
		t.Errorf("120-rune quote should be valid, got %s", reason)
	}
	bad := base
	bad.Quote = strings.Repeat("甲", 121)
	if reason := ValidateCorrection(bad); !strings.Contains(reason, "quote exceeds") {
		t.Errorf("121-rune quote reason = %q, want quote limit", reason)
	}
	missing := base
	missing.ID = ""
	if reason := ValidateCorrection(missing); !strings.Contains(reason, "id") {
		t.Errorf("missing id reason = %q", reason)
	}
	badBy := base
	badBy.By = "admin"
	if reason := ValidateCorrection(badBy); !strings.Contains(reason, "invalid by") {
		t.Errorf("bad by reason = %q", reason)
	}
	badCorrect := base
	badCorrect.Type = CorrectionCorrect
	badCorrect.NewValue = ""
	if reason := ValidateCorrection(badCorrect); !strings.Contains(reason, "new_value") {
		t.Errorf("correct without new_value reason = %q", reason)
	}
}

// TestUntombstoneRevivesValue verifies the tombstone revocation path end to end: a
// tombstone drops the matching record; a later untombstone removes the key and
// the same C2 record fills the empty core slot again.
func TestUntombstoneRevivesValue(t *testing.T) {
	slot := "self|loc.city"
	rec := Record{
		ID: "ut-city", Slot: slot, Value: "synth-city", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-ut", Day: "2026-11-01", N: 3, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}},
	}
	fp := Fingerprint(slot, "synth-city")
	tomb := CorrectionEvent{ID: "ut-tomb", At: "2026-12-01T00:00:00Z", Type: CorrectionTombstone, Slot: slot, ValueFP: fp, By: CorrectionByUser,
		Ref: CorrectionRef{Source: entry.SrcAssistant, Ref: "chats/synth-ut-mark", Day: "2026-12-01", N: 1}}
	untomb := CorrectionEvent{ID: "ut-undo", At: "2026-12-02T00:00:00Z", Type: CorrectionUntombstone, Slot: slot, ValueFP: fp, By: CorrectionByUser,
		Ref: CorrectionRef{Source: entry.SrcAssistant, Ref: "chats/synth-ut-undo", Day: "2026-12-02", N: 1}}

	dTomb := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{rec}, Corrections: []CorrectionEvent{tomb}})
	if len(dTomb.Current) != 0 {
		t.Fatalf("tombstoned slot should have no current: %+v", dTomb.Current)
	}
	if !hasDropped(dTomb, "ut-city", DropTombstone) {
		t.Fatalf("record should be dropped tombstone: %+v", dTomb.Dropped)
	}

	dRevived := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{rec}, Corrections: []CorrectionEvent{tomb, untomb}})
	if len(dRevived.Current) != 1 || dRevived.Current[0].Value != "synth-city" || !dRevived.Current[0].Confirmed {
		t.Fatalf("untombstone should revive the C2 fill: %+v", dRevived.Current)
	}
	if len(dRevived.Dropped) != 0 {
		t.Fatalf("revived record must not be dropped: %+v", dRevived.Dropped)
	}
}

// TestCoordinateTombstoneKey verifies the second invariant key: a correction carrying
// the exact evidence coordinate (ref, day, n) drops the record even when the
// value fingerprint differs (e.g. the value was re-normalized differently).
func TestCoordinateTombstoneKey(t *testing.T) {
	slot := "self|career.role"
	rec := Record{
		ID: "coord-rec", Slot: slot, Value: "synth-role", Kind: entry.KindState,
		Evs: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-coord-line", Day: "2026-11-20", N: 11, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}},
	}
	tomb := CorrectionEvent{
		ID: "coord-tomb", At: "2026-12-01T00:00:00Z", Type: CorrectionTombstone, Slot: slot,
		ValueFP: Fingerprint(slot, "some-other-value"), // value key does not match
		By:      CorrectionByTool,
		Ref:     CorrectionRef{Source: entry.SrcAssistant, Ref: "chats/synth-coord-line", Day: "2026-11-20", N: 11},
	}
	d := Settle(Input{Slot: slot, AsOf: "2026-12-05", Records: []Record{rec}, Corrections: []CorrectionEvent{tomb}})
	if !hasDropped(d, "coord-rec", DropTombstone) {
		t.Fatalf("coordinate tombstone must drop the record: %+v", d.Dropped)
	}
}

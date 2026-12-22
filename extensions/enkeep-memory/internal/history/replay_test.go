package history

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

// Zero-model replay and rule-change tests for the archived answers.

const synthHometownAnswer = `{
  "observations": [
    {
      "facet": "world",
      "type": "bio.hometown",
      "text": "My hometown is Synth Old Town, a generic synthetic place.",
      "domain": "life",
      "kind": "state",
      "vt": {"f": "2008", "p": "year", "b": "event"},
      "ctx": "real",
      "impact": {"moment": "kb_lookup", "action": "answer hometown history"},
      "evidence": [{"n": 1, "quote": "My hometown is Synth Old Town.", "speaker": "Me"}]
    }
  ]
}`

func TestReplayArchiveMonthZeroModel(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2008-07", RawEntry{
		Key: ArchiveKeyFor("synth-chat", "2008-07-01", "fp"), Chat: "synth-chat", Day: "2008-07-01",
		Text: synthHometownAnswer,
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := ReplayArchiveMonth(context.Background(), hs, "2008-07", ReplayOptions{AsOf: "2026-12-05"})
	if err != nil {
		t.Fatalf("ReplayArchiveMonth: %v", err)
	}
	if rep.ModelCalls != 0 {
		t.Fatal("replay must never call a model")
	}
	if rep.RawEntries != 1 || rep.Projections != 1 || rep.Entries != 1 {
		t.Fatalf("replay counts = %+v", rep)
	}
	if rep.SlotResults != 1 {
		t.Fatalf("slot results = %d want 1", rep.SlotResults)
	}
	p := rep.ProjectionsOut[0]
	if len(p.SlotResults) != 1 {
		t.Fatalf("projection slot results = %+v", p.SlotResults)
	}
	d := p.SlotResults[0].Decision
	if len(d.Current) != 1 || d.Current[0].Era != "history" {
		t.Fatalf("stable history fill missing: %+v", d.Current)
	}

	// A tombstone correction keyed to the archived evidence coordinate drops
	// the same record on replay — a settlement-rule change with zero model.
	corr := []settle.CorrectionEvent{{
		ID: "ct-replay-1", At: "2026-12-01T00:00:00Z", Type: settle.CorrectionTombstone,
		Slot: "self|bio.hometown",
		Ref:  settle.CorrectionRef{Source: "S8", Ref: "chats/synth-chat", Day: "2008-07-01", N: 1},
		By:   settle.CorrectionByUser,
	}}
	rep2, err := ReplayArchiveMonth(context.Background(), hs, "2008-07", ReplayOptions{
		AsOf:        "2026-12-05",
		Corrections: corr,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep2.Dropped != 1 {
		t.Fatalf("tombstone replay dropped=%d want 1 (report=%+v)", rep2.Dropped, rep2)
	}
	if rep2.CurrentValues != 0 {
		t.Fatalf("tombstoned replay must have no current, got %d", rep2.CurrentValues)
	}

	// A missing month is an empty success.
	rep3, err := ReplayArchiveMonth(context.Background(), hs, "1999-01", ReplayOptions{AsOf: "2026-12-05"})
	if err != nil || rep3.RawEntries != 0 {
		t.Fatalf("missing month replay err=%v rep=%+v", err, rep3)
	}
}

// TestReplayRuleChangeAliasZeroModel demonstrates that changing a settlement
// input rule (the deterministic alias map) and re-settling the same archived
// answer changes the output while making zero model calls; repeated identical
// replay is byte-stable.
func TestReplayRuleChangeAliasZeroModel(t *testing.T) {
	item := QueueItem{Chat: "synth-chat", Day: "2008-07-01", Fingerprint: "fp"}
	pA, err := ReplaySettlementAt(item, synthHometownAnswer, "2026-12-05", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	curA := pA.SlotResults[0].Decision.Current[0].Value
	if !strings.Contains(curA, "Synth Old Town") {
		t.Fatalf("policy A value = %q", curA)
	}

	// Policy B applies a deterministic alias normalization to the full value.
	aliasKey := strings.ToLower(settle.NormalizeValue(curA, nil))
	aliases := map[string]string{aliasKey: "Canonical Synth Hometown"}
	pB, err := ReplaySettlementAt(item, synthHometownAnswer, "2026-12-05", nil, aliases)
	if err != nil {
		t.Fatal(err)
	}
	curB := pB.SlotResults[0].Decision.Current[0].Value
	if curB != "Canonical Synth Hometown" {
		t.Fatalf("policy B value = %q, want aliased canonical", curB)
	}

	// Policy A repeated is identical (deterministic replay).
	pA2, err := ReplaySettlementAt(item, synthHometownAnswer, "2026-12-05", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if pA2.SlotResults[0].Decision.Current[0].Value != curA {
		t.Fatal("repeated replay not deterministic")
	}
}

// TestReplayArchiveMonthEntryIDsAlignWithExecute verifies that
// ReplayArchiveMonth reconstructs the original queue fingerprint from the
// extract-done index, so replayed Entry IDs are byte-identical to the
// original RunExecute projection.
func TestReplayArchiveMonthEntryIDsAlignWithExecute(t *testing.T) {
	hs, kb, q, _ := setupExecutorStore(t, 1)
	kb.addDay("synth-chat-1", "2010-01-01", []string{"09:00 Me: I have a degree in Synthetic Studies and graduated in 1904."}, "")
	caller := &fakeCaller{answer: synthEduAnswer}
	sink := &memorySink{}
	cfg := DefaultExecConfig()
	cfg.Mode = ModePilot
	cfg.Now = fixedClock()
	cfg.Model = caller
	cfg.Sink = sink
	cfg.MemorySample = func() int64 { return 100 }
	if _, err := RunExecute(context.Background(), ExecDeps{Store: hs, KB: kb, Queue: q, Config: cfg}); err != nil {
		t.Fatalf("RunExecute: %v", err)
	}
	execIDs := map[string]bool{}
	for _, p := range sink.snapshot() {
		for _, e := range p.Entries {
			execIDs[e.ID] = true
		}
	}
	if len(execIDs) != 1 {
		t.Fatalf("expected 1 executed entry, got %d", len(execIDs))
	}

	rep, err := ReplayArchiveMonth(context.Background(), hs, "2010-01", ReplayOptions{AsOf: "2026-12-05"})
	if err != nil {
		t.Fatalf("ReplayArchiveMonth: %v", err)
	}
	replayIDs := map[string]bool{}
	for _, p := range rep.ProjectionsOut {
		for _, e := range p.Entries {
			replayIDs[e.ID] = true
		}
	}
	if len(replayIDs) != len(execIDs) {
		t.Fatalf("replay produced %d ids %v, execute produced %v", len(replayIDs), replayIDs, execIDs)
	}
	for id := range execIDs {
		if !replayIDs[id] {
			t.Fatalf("replay Entry ID %s does not match original execution (replay=%v)", id, replayIDs)
		}
	}
}

// TestReplayArchiveMonthDeduplicatesByKeyLastWins verifies last-valid-for-key
// deduplication across all edge cases:
//  1. [bad, valid] -> later valid retry supersedes earlier truncated line;
//  2. [valid, bad] -> falls back to the last parseable record;
//  3. [valid1, valid2] -> keeps the last valid record's content;
//  4. [bad] only -> returns an error.
func TestReplayArchiveMonthDeduplicatesByKeyLastWins(t *testing.T) {
	hs, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	arch, err := hs.RawArchive()
	if err != nil {
		t.Fatal(err)
	}

	retryKey := ArchiveKeyFor("synth-chat-retry", "2001-01-10", "fp-retry")
	otherKey := ArchiveKeyFor("synth-chat-clean", "2001-01-11", "fp-clean")
	fallbackKey := ArchiveKeyFor("synth-chat-fallback", "2001-01-12", "fp-fallback")
	overwriteKey := ArchiveKeyFor("synth-chat-overwrite", "2001-01-13", "fp-overwrite")

	synthHometownSecond := `{
	  "observations": [
	    {
	      "facet": "world",
	      "type": "bio.hometown",
	      "text": "My hometown is Synth Newer Town, updated synthetic place.",
	      "domain": "life",
	      "kind": "state",
	      "vt": {"f": "2001", "p": "year", "b": "event"},
	      "ctx": "real",
	      "evidence": [{"n": 1, "quote": "My hometown is Synth Newer Town.", "speaker": "Me"}]
	    }
	  ]
	}`

	// 1. [bad, valid] for retryKey.
	if err := arch.Append("2001-01", RawEntry{
		Key:  retryKey,
		Chat: "synth-chat-retry",
		Day:  "2001-01-10",
		At:   "2001-01-01T00:00:00Z",
		Text: `{"observations":[{"facet":"world","type":"bio.hometown","text":"truncated`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2001-01", RawEntry{
		Key:  otherKey,
		Chat: "synth-chat-clean",
		Day:  "2001-01-11",
		At:   "2001-01-01T00:01:00Z",
		Text: synthHometownAnswer,
	}); err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2001-01", RawEntry{
		Key:  retryKey,
		Chat: "synth-chat-retry",
		Day:  "2001-01-10",
		At:   "2001-01-01T00:02:00Z",
		Text: synthHometownAnswer,
	}); err != nil {
		t.Fatal(err)
	}

	// 2. [valid, bad] for fallbackKey -> must fall back to earlier valid record.
	if err := arch.Append("2001-01", RawEntry{
		Key:  fallbackKey,
		Chat: "synth-chat-fallback",
		Day:  "2001-01-12",
		At:   "2001-01-01T00:03:00Z",
		Text: synthHometownAnswer,
	}); err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2001-01", RawEntry{
		Key:  fallbackKey,
		Chat: "synth-chat-fallback",
		Day:  "2001-01-12",
		At:   "2001-01-01T00:04:00Z",
		Text: `{"observations":[{"facet":"world","text":"corrupted trailing retry`,
	}); err != nil {
		t.Fatal(err)
	}

	// 3. [valid1, valid2] with distinct content -> last valid wins.
	if err := arch.Append("2001-01", RawEntry{
		Key:  overwriteKey,
		Chat: "synth-chat-overwrite",
		Day:  "2001-01-13",
		At:   "2001-01-01T00:05:00Z",
		Text: synthHometownAnswer,
	}); err != nil {
		t.Fatal(err)
	}
	if err := arch.Append("2001-01", RawEntry{
		Key:  overwriteKey,
		Chat: "synth-chat-overwrite",
		Day:  "2001-01-13",
		At:   "2001-01-01T00:06:00Z",
		Text: synthHometownSecond,
	}); err != nil {
		t.Fatal(err)
	}

	rep, err := ReplayArchiveMonth(context.Background(), hs, "2001-01", ReplayOptions{AsOf: "2001-06-01"})
	if err != nil {
		t.Fatalf("ReplayArchiveMonth must succeed with last-valid-for-key: %v", err)
	}
	if rep.RawEntries != 7 {
		t.Fatalf("RawEntries = %d, want 7 raw lines scanned", rep.RawEntries)
	}
	if rep.Projections != 4 {
		t.Fatalf("Projections = %d, want 4 deduplicated units", rep.Projections)
	}
	if rep.Entries != 4 {
		t.Fatalf("Entries = %d, want 4", rep.Entries)
	}
	// Verify overwriteKey (4th unique key in first-appearance order) used valid2.
	gotOverwrite := rep.ProjectionsOut[3]
	if gotOverwrite.Item.Chat != "synth-chat-overwrite" || len(gotOverwrite.Entries) != 1 ||
		!strings.Contains(gotOverwrite.Entries[0].Text, "Synth Newer Town") {
		t.Fatalf("expected last valid record for overwriteKey, got %+v", gotOverwrite.Entries)
	}

	// 4. A month containing a key with ONLY a malformed record must still fail.
	badOnlyKey := ArchiveKeyFor("synth-chat-bad", "2001-02-10", "fp-bad")
	if err := arch.Append("2001-02", RawEntry{
		Key:  badOnlyKey,
		Chat: "synth-chat-bad",
		Day:  "2001-02-10",
		At:   "2001-02-01T00:00:00Z",
		Text: `{"observations":[{"facet":"world","text":"broken`,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReplayArchiveMonth(context.Background(), hs, "2001-02", ReplayOptions{AsOf: "2001-06-01"}); err == nil {
		t.Fatal("expected error when a key has no valid archived record")
	}
}

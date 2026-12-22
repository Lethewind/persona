package memsrc

import (
	"testing"
)

func TestFreezeLedgerCadence(t *testing.T) {
	var l *FreezeLedger
	// Nil/empty ledger: initial publish.
	d := l.EvaluateWithClaims("2026-12-05", "sig-a", 0, "", "")
	if !d.Publish || d.Reason != FreezeReasonInitial {
		t.Fatalf("nil ledger decision = %+v, want initial publish", d)
	}
	l = &FreezeLedger{}
	d = l.EvaluateWithClaims("2026-12-05", "sig-a", 0, "", "")
	if !d.Publish || d.Reason != FreezeReasonInitial {
		t.Fatalf("empty ledger decision = %+v, want initial publish", d)
	}
	l.CommitWithClaims("2026-12-05", "sig-a", "hash-1", "2026-12-05T03:40:00Z", 0, FreezeReasonInitial, "", "")
	if l.PublishCount != 1 || l.FrozenDay != "2026-12-05" {
		t.Fatalf("commit state wrong: %+v", l)
	}

	// Same day, same core signature, no new correction event: reuse.
	d = l.EvaluateWithClaims("2026-12-05", "sig-a", 0, "", "")
	if d.Publish || d.Reason != FreezeReasonFrozenSameDay {
		t.Fatalf("same-day unchanged decision = %+v, want frozen reuse", d)
	}
	// Minor fluctuations do not enter the gate inputs: the caller passes the
	// unchanged core signature and correction sequence.
	d = l.EvaluateWithClaims("2026-12-05", "sig-a", 0, "", "")
	if d.Publish {
		t.Fatal("minor entry/atlas fluctuation must not break the same-day freeze")
	}

	// C1 correction event advances the core correction sequence: immediate break.
	d = l.EvaluateWithClaims("2026-12-05", "sig-b", 1, "", "")
	if !d.Publish || d.Reason != FreezeReasonCoreCorrection {
		t.Fatalf("C1 correction decision = %+v, want core_correction publish", d)
	}
	l.CommitWithClaims("2026-12-05", "sig-b", "hash-2", "2026-12-05T12:01:00Z", 1, FreezeReasonCoreCorrection, "", "")
	// After committing the break, the same day re-freezes.
	d = l.EvaluateWithClaims("2026-12-05", "sig-b", 1, "", "")
	if d.Publish || d.Reason != FreezeReasonFrozenSameDay {
		t.Fatalf("post-correction same-day decision = %+v, want reuse", d)
	}

	// A C0 confirm that changes a core value without a new log event also breaks.
	d = l.EvaluateWithClaims("2026-12-05", "sig-c", 1, "", "")
	if !d.Publish || d.Reason != FreezeReasonCoreChange {
		t.Fatalf("core signature change decision = %+v, want core_slot_change", d)
	}

	// New natural day: daily rollover publish even with identical signature/seq.
	d = l.EvaluateWithClaims("2026-12-06", "sig-b", 1, "", "")
	if !d.Publish || d.Reason != FreezeReasonDailyRollover {
		t.Fatalf("next-day decision = %+v, want daily_rollover", d)
	}
}

func TestFreezeLedgerPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	// Missing sidecar loads as an empty ledger without error.
	l, err := LoadFreezeLedger(dir)
	if err != nil || l == nil || l.FrozenDay != "" {
		t.Fatalf("LoadFreezeLedger missing = %+v %v", l, err)
	}
	l.CommitWithClaims("2026-12-05", "sig-x", "hash-x", "2026-12-05T03:40:00Z", 2, FreezeReasonDailyRollover, "", "")
	if err := SaveFreezeLedger(dir, l); err != nil {
		t.Fatal(err)
	}
	got, err := LoadFreezeLedger(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.FrozenDay != "2026-12-05" || got.FrozenCoreSig != "sig-x" ||
		got.FrozenCorrectionSeq != 2 || got.PublishCount != 1 || got.LastReason != FreezeReasonDailyRollover {
		t.Fatalf("ledger round trip mismatch: %+v", got)
	}

	fs := &FrozenSurface{Day: "2026-12-05", Entries: []Entry{
		{ID: "w2:selfcard:identity.name", Text: "Name: Theta", Standing: true, Rank: 1000},
		{ID: "w2:atlas:timeline:00", Text: "2024 · records 3", Standing: true, Rank: 973},
	}}
	if err := SaveFrozenSurface(dir, fs); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadFrozenSurface(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded == nil || loaded.Day != "2026-12-05" || len(loaded.Entries) != 2 ||
		loaded.Entries[0].ID != "w2:selfcard:identity.name" || loaded.Entries[1].Rank != 973 {
		t.Fatalf("frozen surface round trip mismatch: %+v", loaded)
	}

	// Missing surface sidecar returns nil, nil.
	emptyDir := t.TempDir()
	fs2, err := LoadFrozenSurface(emptyDir)
	if err != nil || fs2 != nil {
		t.Fatalf("missing frozen surface = %+v %v", fs2, err)
	}
}

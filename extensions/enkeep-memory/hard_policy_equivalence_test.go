package main

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
)

// TestConfirmedHardPredicateMatchesLedger is the cross-package equivalence table.
// The entry package cannot import ledger (ledger already imports entry), so this
// package is the place where both implementations are visible.
func TestConfirmedHardPredicateMatchesLedger(t *testing.T) {
	statuses := []string{"hard", "active", "HARD", " hard "}
	origins := []string{
		"", ledger.OriginExtracted, ledger.OriginUserAuthored, ledger.OriginSeedConfirmed,
		ledger.OriginSeedHypothesis, "User_Authored", " user_authored ", "Seed_Hypothesis",
	}
	confirmedBy := []string{"", "user", "seed", "evidence_auto", "User", " user "}
	hardReasons := []string{"", ledger.HardUserConfirmed, ledger.HardSeedHard, "violation_promoted", " user_confirmed "}
	userEdited := []bool{false, true}

	cases := 0
	for _, status := range statuses {
		for _, origin := range origins {
			for _, cb := range confirmedBy {
				for _, reason := range hardReasons {
					for _, edited := range userEdited {
						r := &ledger.LedgerRule{
							Status: ledger.RuleStatus(status), Origin: origin, ConfirmedBy: cb,
							HardReason: reason, UserEdited: edited,
						}
						existing := ledger.IsUserOrSeedConfirmed(r)
						wantConfirmed := status == entry.LedgerStatusHard && existing
						got := entry.IsConfirmedHardLedger(status, origin, cb, reason, edited)
						if got != wantConfirmed {
							t.Fatalf("confirmed mismatch for status=%q origin=%q confirmed_by=%q reason=%q edited=%t: got %t want %t (ledger=%t)",
								status, origin, cb, reason, edited, got, wantConfirmed, existing)
						}
						wantAuto := status == entry.LedgerStatusHard && !existing
						gotAuto := entry.IsAutoHardLedger(status, origin, cb, reason, edited)
						if gotAuto != wantAuto {
							t.Fatalf("auto mismatch for status=%q origin=%q confirmed_by=%q reason=%q edited=%t: got %t want %t (ledger=%t)",
								status, origin, cb, reason, edited, gotAuto, wantAuto, existing)
						}
						item := entry.ResidentLedgerItem{
							Status: status, Origin: origin, ConfirmedBy: cb,
							HardReason: reason, UserEdited: edited,
						}
						if item.IsConfirmedHard() != got || item.IsAutoHard() != gotAuto {
							t.Fatalf("ResidentLedgerItem methods disagree for %q/%q/%q/%q/%t", status, origin, cb, reason, edited)
						}
						cases++
					}
				}
			}
		}
	}
	if cases != 4*8*6*5*2 {
		t.Fatalf("table covered %d cases, want %d", cases, 4*8*6*5*2)
	}
}

package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// An automatic (evidence_auto / violation_promoted) ledger rule never reaches Band 0 through its 14-day violation
// count alone; only the ledger's HotSlotEligible (which applies the shadow switch) or a user/seed confirmation admits it.
// Synthetic, neutral English fixtures only.
func TestHotSlotNoRecentViolationBypass(t *testing.T) {
	item := func(id, text, origin, hardReason string, hotEligible bool) entry.ResidentLedgerItem {
		return entry.ResidentLedgerItem{
			ID: id, Kind: entry.LedgerKindRule, Scope: "global", Polarity: "check",
			CompactText: text,
			Status:      entry.LedgerStatusHard, Origin: origin, HardReason: hardReason,
			EvidenceCount: 4, ViolationCount: 5, RecentViol14d: 3, LastEvidenceAt: "2026-12-01",
			HotSlotEligible: hotEligible, PermissionPolarity: entry.PermissionRestrictOrVerify,
		}
	}
	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{
		item("lr-auto-shadow", "Check the jam jar seals before stacking the shelf.", "extracted", "violation_promoted", false),
		item("lr-auto-active", "Never prune apple trees when the bark is frozen.", "extracted", "violation_promoted", true),
		item("lr-user", "Wear gloves when sorting thorny blackberry canes.", "extracted", "user_confirmed", false),
	}}}
	chosen, _ := CompileResident(&store.State{Entries: map[string]*entry.Entry{}}, extras, BudgetTier12K)
	hot := map[string]bool{}
	for _, c := range chosen {
		if c.Bucket == BucketHot {
			hot[c.ID] = true
		}
	}
	if hot["lr-auto-shadow"] {
		t.Fatal("shadow-held automatic rule entered Band 0 through RecentViol14d alone")
	}
	if !hot["lr-auto-active"] {
		t.Fatalf("HotSlotEligible automatic rule must reach Band 0, hot=%v", hot)
	}
	if !hot["lr-user"] {
		t.Fatalf("user-confirmed rule with recent violations must keep the Band 0 shortcut, hot=%v", hot)
	}
}

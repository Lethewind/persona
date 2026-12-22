package overview

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestExplicitHardCueDoesNotWidenContractHardCue(t *testing.T) {
	const cueOnlyQuote = "This is a red line: always inspect greenhouse crate latches."
	if !entry.MatchesExplicitHardCue(cueOnlyQuote) {
		t.Fatalf("expected synthetic quote to match entry.MatchesExplicitHardCue")
	}
	if contractHardCue.MatchString(cueOnlyQuote) {
		t.Fatalf("explicit hard-rule quote unexpectedly matched overview.contractHardCue")
	}

	// A user-confirmed correction carrying only explicitHardCue wording (and no contractHardCue
	// frustration term) must NOT become hard through contractHard(cueHits > 0 && userConfirmed).
	eCueOnly := &entry.Entry{
		ID:     "e-contract-explicit-only",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   "Inspect greenhouse crate latches before moving pallets",
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-1",
			Day:          "2026-12-10",
			Who:          entry.WhoSelf,
			Role:         "user",
			Authority:    entry.AuthDirectSelfCorrection,
			SessionClass: entry.SessionDirectHuman,
			Quote:        cueOnlyQuote,
		}},
	}
	st := &store.State{Entries: map[string]*entry.Entry{eCueOnly.ID: eCueOnly}}
	if hard, corrDays := contractHard(st, []string{eCueOnly.ID}, "2026-12-15"); hard || corrDays != 1 {
		t.Fatalf("contractHard(explicit-only) = (%v, %d), want (false, 1)", hard, corrDays)
	}

	// Control: existing contractHardCue + userConfirmed continues to evaluate hard == true.
	eFrustration := &entry.Entry{
		ID:     "e-contract-frustration",
		Facet:  entry.Interaction,
		Grain:  entry.Action,
		Type:   "correction",
		Text:   "Inspect greenhouse crate latches before moving pallets",
		Status: entry.Stable,
		Origin: entry.SelfReport,
		Evidence: []entry.Evidence{{
			Source:       entry.SrcAssistant,
			Ref:          "chats/orchard-2",
			Day:          "2026-12-10",
			Who:          entry.WhoSelf,
			Role:         "user",
			Authority:    entry.AuthDirectSelfCorrection,
			SessionClass: entry.SessionDirectHuman,
			Quote:        "Stop doing that without checking crate latches first.",
		}},
	}
	st2 := &store.State{Entries: map[string]*entry.Entry{eFrustration.ID: eFrustration}}
	if hard, corrDays := contractHard(st2, []string{eFrustration.ID}, "2026-12-15"); !hard || corrDays != 1 {
		t.Fatalf("contractHard(frustration + userConfirmed) = (%v, %d), want (true, 1)", hard, corrDays)
	}
}

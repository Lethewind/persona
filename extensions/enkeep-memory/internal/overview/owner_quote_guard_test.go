package overview

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestOverviewUserQuoteAndViolationsRejectAutomatedHints(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
			"host-a/ses-human": {
				SessionClass: entry.SessionDirectHuman,
			},
		},
	}
	autoEv := entry.Evidence{
		Source:    entry.SrcAgent,
		Ref:       "agents/host-a/ses-auto",
		Day:       "2026-12-12",
		Who:       entry.WhoSelf,
		Role:      "user",
		Authority: entry.AuthDirectSelfStatement,
		Quote:     "Never skip the synthetic checklist",
	}
	if isUserQuote(st, autoEv) {
		t.Fatalf("isUserQuote must reject evidence from ByPersona/dispatched session")
	}
	humanEv := entry.Evidence{
		Source:       entry.SrcAgent,
		Ref:          "agents/host-a/ses-human",
		Day:          "2026-12-12",
		Who:          entry.WhoSelf,
		Role:         "user",
		Authority:    entry.AuthDirectSelfStatement,
		SessionClass: entry.SessionDirectHuman,
		Quote:        "Always confirm before rewriting config files",
	}
	if !isUserQuote(st, humanEv) {
		t.Fatalf("isUserQuote must admit clean direct_human evidence")
	}
	// cutoff is an exclusive upper bound (ev.Day < cutoff); use 2026-12-13 so
	// both 2026-12-12 rows pass the date filter and actually exercise IsOwnerQuote.
	if isPrincipleDirectUserQuote(st, autoEv, "2026-12-13") {
		t.Fatalf("isPrincipleDirectUserQuote must reject evidence from ByPersona/dispatched session")
	}
	if !isPrincipleDirectUserQuote(st, humanEv, "2026-12-13") {
		t.Fatalf("isPrincipleDirectUserQuote must admit clean direct_human evidence before cutoff")
	}

	e := &entry.Entry{
		ID:       "i-auto-corr",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Type:     "correction",
		Status:   entry.Stable,
		Evidence: []entry.Evidence{autoEv},
	}
	st.Entries = map[string]*entry.Entry{e.ID: e}
	refs, days := countCorrectionsInRange(st, []string{e.ID}, "2026-12-01", "2026-12-31")
	if len(refs) != 0 || len(days) != 0 {
		t.Fatalf("countCorrectionsInRange admitted automated evidence: refs=%v days=%v", refs, days)
	}
}

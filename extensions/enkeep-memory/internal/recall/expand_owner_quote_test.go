package recall

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestUserQuotesWithExcludesAutomatedSessionHint(t *testing.T) {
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
	e := &entry.Entry{
		ID: "e-recall",
		Evidence: []entry.Evidence{
			{
				Source:       entry.SrcAgent,
				Ref:          "agents/host-a/ses-human",
				Day:          "2026-12-10",
				Who:          entry.WhoSelf,
				Role:         "user",
				SessionClass: entry.SessionDirectHuman,
				Quote:        "Direct human line",
			},
			{
				Source:    entry.SrcAgent,
				Ref:       "agents/host-a/ses-auto",
				Day:       "2026-12-12",
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Quote:     "Dispatched prompt line",
			},
		},
	}
	got := UserQuotesWith(st, e, 3)
	if len(got) != 1 || got[0] != "原话：「Direct human line」（2026-12-10）" {
		t.Fatalf("UserQuotesWith = %v, want only direct human line", got)
	}
}

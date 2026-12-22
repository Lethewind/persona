package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestQuoteWithExcludesAutomatedSessionHint(t *testing.T) {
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
		ID: "e-quote",
		Evidence: []entry.Evidence{
			{
				Source:       entry.SrcAgent,
				Ref:          "agents/host-a/ses-human",
				Day:          "2026-12-10",
				Who:          entry.WhoSelf,
				Role:         "user",
				SessionClass: entry.SessionDirectHuman,
				Quote:        "Human quote kept",
			},
			{
				Source:    entry.SrcAgent,
				Ref:       "agents/host-a/ses-auto",
				Day:       "2026-12-12",
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Quote:     "Automated prompt must not appear",
			},
		},
	}
	got := QuoteWith(st, e)
	if got == "" || got == "原话：「Automated prompt must not appear」（2026-12-12）" {
		t.Fatalf("QuoteWith selected automated quote: %q", got)
	}
	if got != "原话：「Human quote kept」（2026-12-10）" {
		t.Fatalf("QuoteWith = %q, want human quote", got)
	}
}

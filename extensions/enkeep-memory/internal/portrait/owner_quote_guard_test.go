package portrait

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestPortraitHasDirectSelfStatementRejectsAutomatedHint(t *testing.T) {
	st := &store.State{
		SeenSessions: map[string]*store.SeenSession{
			"host-a/ses-auto": {
				ByPersona:    true,
				SessionClass: entry.SessionDispatchedTask,
			},
		},
	}
	e := &entry.Entry{
		ID: "j-auto",
		Evidence: []entry.Evidence{{
			Source:    entry.SrcAgent,
			Ref:       "agents/host-a/ses-auto",
			Day:       "2026-12-12",
			Who:       entry.WhoSelf,
			Role:      "user",
			Authority: entry.AuthDirectSelfStatement,
			Quote:     "Dispatched prompt line",
		}},
	}
	if hasDirectSelfStatement(st, e) {
		t.Fatalf("hasDirectSelfStatement must reject evidence backed by automated session hint")
	}
}

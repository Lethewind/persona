package people

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestCardUserEvalQuoteRejectsAutomatedSessionHint(t *testing.T) {
	e := &entry.Entry{
		ID:     "p-eval-1",
		Facet:  entry.People,
		Grain:  entry.Action,
		Status: entry.Stable,
		Person: "person:alice",
		Part:   entry.PartUserEval,
		Type:   "opinion",
		Text:   "Alice reviews API designs thoroughly",
		Last:   "2026-12-12",
		Evidence: []entry.Evidence{
			{
				Source:    entry.SrcAgent,
				Ref:       "agents/host-a/ses-auto",
				Day:       "2026-12-12",
				Who:       entry.WhoSelf,
				Role:      "user",
				Authority: entry.AuthDirectSelfStatement,
				Quote:     "Automated task text about Alice",
			},
			{
				Source:       entry.SrcAssistant,
				Ref:          "chats/c1",
				Day:          "2026-12-11",
				Who:          entry.WhoSelf,
				Role:         "user",
				Authority:    entry.AuthDirectSelfStatement,
				SessionClass: entry.SessionDirectHuman,
				Quote:        "Alice always catches edge cases early",
			},
		},
	}
	c := BuildCard(Input{
		Entries: map[string]*entry.Entry{e.ID: e},
		Contacts: map[string]*entry.Contact{
			"person:alice": {Person: "person:alice", Name: "Alice"},
		},
		Today: "2026-12-12",
		QuoteHint: func(ref string) entry.SessionQuoteHint {
			if ref == "agents/host-a/ses-auto" {
				return entry.SessionQuoteHint{ByPersona: true, SessionClass: entry.SessionDispatchedTask}
			}
			return entry.SessionQuoteHint{}
		},
	}, "person:alice")
	if c == nil {
		t.Fatal("BuildCard returned nil")
	}
	sawHuman := false
	for _, lines := range c.Parts {
		for _, ln := range lines {
			for _, q := range ln.Quotes {
				if q.Text == "Automated task text about Alice" {
					t.Fatalf("PartUserEval card line admitted automated quote: %+v", q)
				}
				if q.Text == "Alice always catches edge cases early" {
					sawHuman = true
				}
			}
		}
	}
	if !sawHuman {
		t.Fatalf("expected direct human quote to remain in card Parts: %+v", c.Parts)
	}
}

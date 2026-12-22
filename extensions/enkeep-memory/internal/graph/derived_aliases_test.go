package graph

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are strictly synthetic placeholders.

func derivedTokensOf(list []entry.DerivedAlias) []string {
	out := make([]string, 0, len(list))
	for _, da := range list {
		out = append(out, da.Token)
	}
	return out
}

func TestPersonDerivedAliasesFromGraph_Filters(t *testing.T) {
	st := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:p1": {Name: "SynthPol Mockel", Aliases: nil},
			"person:p2": {Name: "Vertex Stubley", Aliases: nil},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-p1": {
					ID:     "n-p1",
					Type:   "person",
					Name:   "SynthPol Mockel",
					Status: "active",
					Refs:   []string{"people/p1"},
					Aliases: []store.Alias{
						// Filter 1: NFKC + whitespace + case equal to own main name -> dropped
						{Name: "  ＳＹＮＴＨＰＯＬ   Ｍｏｃｋｅｌ ", From: "extract"},
						{Name: "synthpol mockel", From: "extract"},
						{Name: "person:SynthPol Mockel", From: "v04_prefix_strip"},
						// Filter 2: single char, 2-letter Latin, pure digits, generic titles, paths -> dropped
						{Name: "乙", From: "extract"},
						{Name: "Ka", From: "extract"},
						{Name: "12345", From: "extract"},
						{Name: "Manager", From: "extract"},
						{Name: "老板", From: "extract"},
						{Name: "同事", From: "extract"},
						{Name: "org/lead", From: "extract"},
						// Valid globally unique true aliases -> kept
						{Name: "Synthix", From: "extract", Evidence: &store.Evidence{Chat: "chats/team", Day: "2026-11-28", N: 4}},
						{Name: "乙柒玖", From: "owner"},
					},
				},
				// Merged node into n-p1 belongs to the SAME person -> does not self-collide, emits graph_merge.
				"n-p1-merged": {
					ID:         "n-p1-merged",
					Type:       "person",
					Name:       "Rhex",
					Status:     "active",
					MergedInto: "n-p1",
				},
				"n-p2": {
					ID:     "n-p2",
					Type:   "person",
					Name:   "Vertex Stubley",
					Status: "active",
					Refs:   []string{"people/p2"},
					Aliases: []store.Alias{
						{Name: "Vex", From: "extract"},
					},
				},
			},
		},
	}

	got := PersonDerivedAliasesFromGraph(st)
	if len(got) != 2 {
		t.Fatalf("got derived alias map for %d persons, want 2: %+v", len(got), got)
	}

	p1 := got["person:p1"]
	toks := derivedTokensOf(p1)
	want := []string{"乙柒玖", "Rhex", "Synthix"}
	if !slices.Equal(toks, want) {
		t.Fatalf("person:p1 derived tokens = %v, want %v (full=%+v)", toks, want, p1)
	}
	if p1[0].From != "graph_owner" || p1[1].From != "graph_merge" || p1[2].From != "graph_extract" {
		t.Fatalf("unexpected From priority order: %+v", p1)
	}
	if p1[2].Evidence == "" {
		t.Fatalf("expected non-empty Evidence on Synthix: %+v", p1[2])
	}

	// Hard invariant: PersonDerivedAliasesFromGraph is strictly read-only and never touches Contact.Aliases.
	if len(st.Contacts["person:p1"].Aliases) != 0 || len(st.Contacts["person:p2"].Aliases) != 0 {
		t.Fatalf("Contact.Aliases was mutated: p1=%v p2=%v", st.Contacts["person:p1"].Aliases, st.Contacts["person:p2"].Aliases)
	}
}

func TestPersonDerivedAliasesFromGraph_InvariantSubstringCollision(t *testing.T) {
	st := &store.State{
		Contacts: map[string]*entry.Contact{
			"person:a":       {Name: "甲柒捌"},
			"person:b":       {Name: "丙壹贰"},
			"person:c":       {Name: "Chiron Samplo"},
			"person:d":       {Name: "Omega"},
			"person:e":       {Name: "Sy"},
			"person:removed": {Name: "壬癸", Manual: "removed"},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-a": {
					ID:     "n-a",
					Type:   "person",
					Name:   "甲柒捌",
					Status: "active",
					Refs:   []string{"people/a"},
					Aliases: []store.Alias{
						// invariant forward CJK substring collision: "壹贰" is a substring of active contact "丙壹贰" -> EXCLUDE
						{Name: "壹贰", From: "extract"},
						// invariant forward CJK substring collision against another node's alias "小柒拾" -> EXCLUDE
						{Name: "柒拾", From: "extract"},
						// invariant forward short English substring collision: "Chi" is a substring of "Chiron Samplo" -> EXCLUDE
						{Name: "Chi", From: "extract"},
						// invariant reverse substring collision: "OmegaProxley" contains active person "Omega" -> EXCLUDE
						{Name: "OmegaProxley", From: "extract"},
						// Exact collision with another active node's alias "SharedNick" -> EXCLUDE
						{Name: "SharedNick", From: "extract"},
						// Non-substantive 2-letter contact "Sy" must NOT falsely block unrelated valid alias "SynthPol" -> KEEP
						{Name: "SynthPol", From: "extract"},
						// Removed contact ("壬癸") and archived node ("Zyx") must NOT block valid aliases -> KEEP
						{Name: "壬癸", From: "extract"},
						{Name: "Zyx", From: "extract"},
					},
				},
				"n-b": {
					ID:     "n-b",
					Type:   "person",
					Name:   "丙壹贰",
					Status: "active",
					Refs:   []string{"people/b"},
					Aliases: []store.Alias{
						{Name: "小柒拾", From: "extract"},
						{Name: "SharedNick", From: "extract"},
					},
				},
				"n-c": {
					ID:     "n-c",
					Type:   "person",
					Name:   "Chiron Samplo",
					Status: "active",
					Refs:   []string{"people/c"},
				},
				"n-d": {
					ID:     "n-d",
					Type:   "person",
					Name:   "Omega",
					Status: "active",
					Refs:   []string{"people/d"},
				},
				"n-archived": {
					ID:     "n-archived",
					Type:   "person",
					Name:   "Zyx",
					Status: "archived",
				},
			},
		},
	}

	got := PersonDerivedAliasesFromGraph(st)
	toks := derivedTokensOf(got["person:a"])

	for _, forbidden := range []string{"壹贰", "柒拾", "Chi", "OmegaProxley", "SharedNick"} {
		if slices.Contains(toks, forbidden) {
			t.Errorf("invariant collision token %q leaked into person:a DerivedAliases: %v", forbidden, toks)
		}
	}
	for _, required := range []string{"SynthPol", "壬癸", "Zyx"} {
		if !slices.Contains(toks, required) {
			t.Errorf("valid non-colliding token %q missing from person:a DerivedAliases: %v", required, toks)
		}
	}
	// SharedNick must also be excluded from person:b.
	if slices.Contains(derivedTokensOf(got["person:b"]), "SharedNick") {
		t.Errorf("exact collision token SharedNick leaked into person:b DerivedAliases: %v", derivedTokensOf(got["person:b"]))
	}
}

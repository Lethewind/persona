package memsrc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// All fixtures in this file are strictly synthetic neutral English placeholders.

// simulateDecisionsQuery replicates Hub's scene-gated decisions_query matching:
// substring AND match across text/subjects, plus strict category gating (e.g. group/outbound
// passes allowedCats=nil so categories=["relationships"] is 100% blocked).
func simulateDecisionsQuery(entries []Entry, terms []string, allowedCats map[string]bool) []Entry {
	var out []Entry
	for _, e := range entries {
		blocked := false
		for _, c := range e.Categories {
			if !allowedCats[c] {
				blocked = true
				break
			}
		}
		if blocked {
			continue
		}
		allMatch := true
		for _, raw := range terms {
			term := strings.ToLower(strings.TrimSpace(raw))
			if term == "" {
				continue
			}
			hit := strings.Contains(strings.ToLower(e.Text), term)
			if !hit {
				for _, s := range e.Subjects {
					if strings.Contains(strings.ToLower(s), term) {
						hit = true
						break
					}
				}
			}
			if !hit {
				allMatch = false
				break
			}
		}
		if allMatch {
			out = append(out, e)
		}
	}
	return out
}

func TestAttachDerivedAliasesReadOnlyAndSubjectsBudget(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st := &store.State{
		Entries: map[string]*entry.Entry{},
		Contacts: map[string]*entry.Contact{
			"person:alpha": {Name: "SynthPol Mockel", Aliases: []string{"UserBoundAlias"}},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-alpha": {
					ID:     "n-alpha",
					Type:   "person",
					Name:   "SynthPol Mockel",
					Status: "active",
					Refs:   []string{"people/alpha"},
					Aliases: []store.Alias{
						{Name: "SynthixGraph", From: "extract"},
						{Name: "OwnerNick", From: "owner"},
						// Oversized multi-byte alias (>80 B UTF-8) must be clipped cleanly to <= 80 B without invalid UTF-8.
						{Name: strings.Repeat("长别名测试", 8), From: "extract"},
					},
				},
			},
		},
	}

	input := []entry.PersonPortraitExport{
		{
			Person:       "person:alpha",
			Name:         "SynthPol Mockel",
			PortraitTier: entry.PortraitTierFocus,
			Aliases:      []string{"UserBoundAlias"},
			// 5 project subjects supplied (including one >80 B UTF-8); only <= 3 extra projects should be kept and clipped <= 80 B.
			Subjects:         []string{"ProjectA", "ProjectB", strings.Repeat("长项目名称", 8), "ProjectD", "ProjectE"},
			Facts:            []string{strings.Repeat("Owns release verification across services. ", 6)},
			Commitments:      []string{strings.Repeat("Deliver weekly status checklist by Friday. ", 5)},
			Advice:           strings.Repeat("Bring spare tomato seedlings along. ", 4),
			PortraitSummary:  strings.Repeat("Experienced orchard keeper focused on pruning apple trees. ", 4),
			Inferred:         []string{strings.Repeat("Prefers clay pots for growing young basil. ", 4)},
			UserEvals:        []string{strings.Repeat("Repairs bicycle chains in the old shed. ", 4)},
			ReportedMentions: []string{strings.Repeat("Quoted by Rho as fond of plum jam recipes. ", 4)},
			UpdatedAt:        "2026-12-01",
		},
	}

	attached := AttachDerivedAliases(st, input)

	// Hard isolation: neither st.Contacts nor input[0].Aliases may be mutated.
	if !slices.Equal(st.Contacts["person:alpha"].Aliases, []string{"UserBoundAlias"}) {
		t.Fatalf("st.Contacts.Aliases mutated: %v", st.Contacts["person:alpha"].Aliases)
	}
	if !slices.Equal(input[0].Aliases, []string{"UserBoundAlias"}) {
		t.Fatalf("input Aliases mutated: %v", input[0].Aliases)
	}
	if len(input[0].DerivedAliases) != 0 {
		t.Fatalf("input slice mutated in place: %+v", input[0].DerivedAliases)
	}
	if len(attached[0].DerivedAliases) < 2 {
		t.Fatalf("expected graph derived aliases attached, got %+v", attached[0].DerivedAliases)
	}

	page, _, err := HubPageWith(st, nil, []Extra{{PersonPortraits: attached}}, Params{Limit: 100})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}

	var factEntry, portEntry *Entry
	for i := range page.Entries {
		e := &page.Entries[i]
		switch e.ID {
		case "person:fact:alpha":
			factEntry = e
		case "person:portrait:alpha":
			portEntry = e
		}
	}
	if factEntry == nil || portEntry == nil {
		t.Fatalf("missing dual-channel entries: fact=%v portrait=%v", factEntry != nil, portEntry != nil)
	}

	for _, e := range []*Entry{factEntry, portEntry} {
		// Verify body compression <= maxPersonEntryBytes (280 B) and valid UTF-8.
		if len(e.Text) > maxPersonEntryBytes {
			t.Errorf("%s body exceeded %d B: got %d B (%q)", e.ID, maxPersonEntryBytes, len(e.Text), e.Text)
		}
		if !utf8.ValidString(e.Text) {
			t.Errorf("%s body contains invalid UTF-8: %q", e.ID, e.Text)
		}
		// Verify MaxSubjects <= 16 and every subject <= MaxSubject (80 B UTF-8) and valid UTF-8.
		if len(e.Subjects) > MaxSubjects {
			t.Errorf("%s subjects len=%d > MaxSubjects=%d", e.ID, len(e.Subjects), MaxSubjects)
		}
		for _, s := range e.Subjects {
			if len(s) > MaxSubject {
				t.Errorf("%s subject %q exceeds %d UTF-8 bytes (%d B)", e.ID, s, MaxSubject, len(s))
			}
			if !utf8.ValidString(s) {
				t.Errorf("%s subject %q is invalid UTF-8", e.ID, s)
			}
		}
		// Verify strict priority order: CanonicalName -> Contact.Aliases -> DerivedAliases -> <= 3 core projects.
		if len(e.Subjects) < 4 || e.Subjects[0] != "SynthPol Mockel" || e.Subjects[1] != "UserBoundAlias" || e.Subjects[2] != "OwnerNick" || e.Subjects[3] != "SynthixGraph" {
			t.Errorf("%s subject priority mismatch: %v", e.ID, e.Subjects)
		}
		if slices.Contains(e.Subjects, "ProjectD") || slices.Contains(e.Subjects, "ProjectE") {
			t.Errorf("%s exceeded 3 extra project subjects cap: %v", e.ID, e.Subjects)
		}
	}
}

func TestDualChannelRelationshipsZeroLeakInGroupAndOutbound(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	st := &store.State{
		Entries: map[string]*entry.Entry{},
		Contacts: map[string]*entry.Contact{
			"person:focus1": {Name: "Ionic Fixa"},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-focus1": {
					ID:     "n-focus1",
					Type:   "person",
					Name:   "Ionic Fixa",
					Status: "active",
					Refs:   []string{"people/focus1"},
					Aliases: []store.Alias{
						{Name: "IonFix", From: "extract"},
					},
				},
			},
		},
	}

	privateMarkers := []string{
		"PRIVATE_SUMMARY_SECRET",
		"PRIVATE_INFERRED_STYLE",
		"PRIVATE_USER_EVAL_NOTE",
		"PRIVATE_REPORTED_QUOTE",
	}
	exports := AttachDerivedAliases(st, []entry.PersonPortraitExport{
		{
			Person:           "person:focus1",
			Name:             "Ionic Fixa",
			PortraitTier:     entry.PortraitTierFocus,
			Facts:            []string{"Leads integration testing for DemoGateway"},
			Commitments:      []string{"Publish API compatibility matrix on Thursday"},
			Advice:           "Bring seed packets before spring planting",
			PortraitSummary:  privateMarkers[0],
			Inferred:         []string{privateMarkers[1]},
			UserEvals:        []string{privateMarkers[2]},
			ReportedMentions: []string{privateMarkers[3]},
			UpdatedAt:        "2026-12-01",
		},
	})

	page, _, err := HubPageWith(st, nil, []Extra{{PersonPortraits: exports}}, Params{Limit: 100})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}

	// Group / Outbound scene: relationships category NOT allowed -> strictly 0% leakage for both canonical name & derived alias.
	for _, query := range []string{"Ionic Fixa", "IonFix"} {
		groupHits := simulateDecisionsQuery(page.Entries, []string{query}, nil)
		if len(groupHits) != 1 || groupHits[0].ID != "person:fact:focus1" {
			t.Fatalf("group/outbound query(%q) got %+v, want solely [person:fact:focus1]", query, groupHits)
		}
		if groupHits[0].Standing || len(groupHits[0].Categories) != 0 {
			t.Fatalf("person:fact must be Standing=false and Categories=nil: %+v", groupHits[0])
		}
		for _, secret := range privateMarkers {
			if strings.Contains(groupHits[0].Text, secret) {
				t.Fatalf("CRITICAL PRIVACY LEAK in group/outbound scene for query(%q): %q leaked into %q", query, secret, groupHits[0].Text)
			}
		}
	}

	// Private 1:1 scene (relationships allowed): querying by read-only DerivedAlias hits BOTH fact & portrait!
	privHits := simulateDecisionsQuery(page.Entries, []string{"IonFix"}, map[string]bool{entry.CatRelationships: true})
	if len(privHits) != 2 {
		t.Fatalf("private 1:1 query(IonFix) got %d hits, want 2: %+v", len(privHits), privHits)
	}
	var ids []string
	for _, h := range privHits {
		ids = append(ids, h.ID)
		if h.ID == "person:portrait:focus1" {
			if h.Standing || !slices.Equal(h.Categories, []string{entry.CatRelationships}) {
				t.Fatalf("person:portrait invariants violated: %+v", h)
			}
		}
	}
	if !slices.Contains(ids, "person:fact:focus1") || !slices.Contains(ids, "person:portrait:focus1") {
		t.Fatalf("private 1:1 query(IonFix) ids = %v, want both fact and portrait", ids)
	}
}

func TestEnvProcedureSubjectsAndSkeletonTripleRank(t *testing.T) {
	prevNow := nowFn
	nowFn = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	defer func() { nowFn = prevNow }()

	envEntry := &entry.Entry{
		ID:             "i-env-1",
		Facet:          entry.Tools,
		Type:           "procedure",
		MemoryClass:    entry.ClassOpsRunbook,
		MemoryClassV06: entry.ClassEnvProcedure,
		Text:           "Restart demo-worker via /opt/demo-svc/run.sh --port 9091",
		Status:         entry.Stable,
		Count:          3,
		Last:           "2026-12-01",
		Object:         "demo-worker",
		Impact:         entry.Impact{Object: "demo-svc"},
		Scopes:         []entry.Scope{{Kind: entry.ScopeRuntime, Name: "staging-box"}},
	}
	worldDecision := &entry.Entry{
		ID:      "i-dec-1",
		Facet:   entry.World,
		Type:    "decision",
		Text:    "Adopt gRPC streaming for telemetry-router v2",
		Status:  entry.Stable,
		Count:   3,
		Last:    "2026-12-01",
		Object:  "telemetry-router",
		Subject: "Platform Team",
	}
	skeletonTriple := &entry.Entry{
		ID:        "i-skel-1",
		Facet:     entry.World,
		Type:      "relation",
		Predicate: "owns",
		Subject:   "SynthPol Mockel",
		Object:    "demo-worker",
		Text:      "SynthPol Mockel owns demo-worker",
		Status:    entry.Stable,
		Count:     12,
		Last:      "2026-12-01",
	}
	anchoredRule := &entry.Entry{
		ID:     "i-rule-1",
		Facet:  entry.Workflow,
		Type:   "rule",
		Text:   "Run smoke verification before deploying demo-worker changes",
		Status: entry.Stable,
		Count:  3,
		Last:   "2026-12-01",
		Object: "demo-worker",
		Origin: entry.Behavior,
		Impact: entry.Impact{Object: "demo-worker"},
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "demo-worker"}},
	}

	st := &store.State{
		Entries: map[string]*entry.Entry{
			envEntry.ID:       envEntry,
			worldDecision.ID:  worldDecision,
			skeletonTriple.ID: skeletonTriple,
			anchoredRule.ID:   anchoredRule,
		},
	}

	// Verify env_procedure and open World decision Subjects enrichment.
	envSubjs := Subjects(st, envEntry)
	for _, want := range []string{"demo-worker", "demo-svc", "staging-box"} {
		if !slices.Contains(envSubjs, want) {
			t.Errorf("env_procedure Subjects = %v, missing %q", envSubjs, want)
		}
	}
	decSubjs := Subjects(st, worldDecision)
	for _, want := range []string{"telemetry-router", "Platform Team"} {
		if !slices.Contains(decSubjs, want) {
			t.Errorf("world decision Subjects = %v, missing %q", decSubjs, want)
		}
	}

	// Verify pure non-user-owned skeleton triple ranks <= 450 (still > 9), strictly below anchored rules & env_procedure.
	skelRank := Rank(skeletonTriple)
	ruleRank := Rank(anchoredRule)
	envRank := Rank(envEntry)
	if skelRank <= 9 || skelRank > 450 {
		t.Fatalf("skeleton triple rank = %d, want in (9, 450]", skelRank)
	}
	if ruleRank < 750 || envRank < 750 {
		t.Fatalf("expected anchored rule (%d) and env_procedure (%d) ranks >= 750", ruleRank, envRank)
	}
	if !(skelRank < ruleRank && skelRank < envRank) {
		t.Fatalf("expected skeleton (%d) < rule (%d) and env (%d)", skelRank, ruleRank, envRank)
	}
	_ = fmt.Sprintf("ranks: skel=%d rule=%d env=%d", skelRank, ruleRank, envRank)
}

package curate

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Curate-side history-era isolation predicates. All fixtures are synthetic.
// These tests pin the two curate halves of history-era isolation: history-era
// evidence never feeds the global active-day set and never promotes rule/trait
// entries by frequency. The slot-adjudication half is covered by
// internal/settle history-era fixtures and the history executor tests.

func synthHistoryEvidence(day string) entry.Evidence {
	return entry.Evidence{
		Source: entry.SrcChat, Ref: "chats/synth-history", Day: day, N: 1,
		Speaker: "Me", Who: entry.WhoSelf, Role: "user", Era: entry.EraHistory,
	}
}

func TestHistoryEraPredicates(t *testing.T) {
	histOnly := &entry.Entry{
		ID:       "e-hist-only",
		Evidence: []entry.Evidence{synthHistoryEvidence("2015-01-01"), synthHistoryEvidence("2015-02-01")},
	}
	if !EntryAllHistoryEvidence(histOnly) {
		t.Fatal("an entry whose rows all carry era=history must be all-history")
	}
	if !EvidenceIsHistory(histOnly.Evidence[0]) {
		t.Fatal("EvidenceIsHistory must recognize the stamp")
	}

	mixed := &entry.Entry{ID: "e-mixed", Evidence: []entry.Evidence{
		synthHistoryEvidence("2015-01-01"),
		{Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2024-01-01", Who: entry.WhoSelf, Role: "user"},
	}}
	if EntryAllHistoryEvidence(mixed) {
		t.Fatal("a mixed-era entry must not be classified all-history")
	}

	legacy := &entry.Entry{ID: "e-legacy", Evidence: []entry.Evidence{
		{Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2024-01-01"},
	}}
	if EntryAllHistoryEvidence(legacy) || EvidenceIsHistory(legacy.Evidence[0]) {
		t.Fatal("unstamped legacy evidence must not be history")
	}

	// HistoryFreeOccurrences drops history days and dedups live (ref,day).
	occ := HistoryFreeOccurrences(mixed)
	if len(occ) != 1 {
		t.Fatalf("history-free occurrences = %+v, want only the 2024 live day", occ)
	}
	if occ[0].day != "2024-01-01" || occ[0].ref != "chats/synth-live" {
		t.Fatalf("unexpected occurrence %+v", occ[0])
	}

	ruleHist := &entry.Entry{Kind: entry.KindRule, Evidence: histOnly.Evidence}
	if !HistoryOnlyRuleOrTrait(ruleHist) {
		t.Fatal("history-only rule must be blocked from frequency promotion")
	}
	traitHist := &entry.Entry{Kind: entry.KindTrait, Evidence: histOnly.Evidence}
	if !HistoryOnlyRuleOrTrait(traitHist) {
		t.Fatal("history-only trait must be blocked from frequency promotion")
	}
	ruleLive := &entry.Entry{Kind: entry.KindRule, Evidence: legacy.Evidence}
	if HistoryOnlyRuleOrTrait(ruleLive) {
		t.Fatal("a live rule must not be blocked by the history predicate")
	}
	stateHist := &entry.Entry{Kind: entry.KindState, Evidence: histOnly.Evidence}
	if HistoryOnlyRuleOrTrait(stateHist) {
		t.Fatal("slot state entries are adjudicated by the settler, not the rule/trait gate")
	}
}

// TestThresholdSettleHistoryRuleNotPromoted is the end-to-end predicate at
// the status decision boundary: a history-only rule with three recurrence
// days that would clear the stable threshold stays Candidate with the history-era
// guard reason; the same evidence without the era stamp promotes to Stable.
func TestThresholdSettleHistoryRuleNotPromoted(t *testing.T) {
	histEv := []entry.Evidence{
		synthHistoryEvidence("2015-01-01"),
		synthHistoryEvidence("2015-02-01"),
		synthHistoryEvidence("2015-03-01"),
	}
	histEv[1].Ref = "chats/synth-history-2"
	histEv[2].Ref = "chats/synth-history-3"
	histRule := &entry.Entry{
		ID: "e-hist-rule", Facet: entry.Interaction, Grain: entry.Action,
		Kind: entry.KindRule, Status: entry.Candidate, Origin: entry.Behavior,
		Text:     "synthetic historical collaboration rule",
		Evidence: histEv, First: "2015-01-01", Last: "2015-03-01", Count: 3,
	}
	tally := Tally{
		For: []occurrence{
			{ref: "chats/synth-history", day: "2015-01-01"},
			{ref: "chats/synth-history-2", day: "2015-02-01"},
			{ref: "chats/synth-history-3", day: "2015-03-01"},
		},
		Days: []string{"2015-01-01", "2015-02-01", "2015-03-01"},
	}
	d, ask := Settle(&store.State{}, histRule, tally, "2026-12-05")
	if d.Status != entry.Candidate {
		t.Fatalf("history-only rule status = %s, want candidate (decision=%+v)", d.Status, d)
	}
	if !strings.Contains(d.Why, "history-era settler path") {
		t.Fatalf("history rule decision reason = %q, want a history-era settler path marker", d.Why)
	}
	if ask {
		t.Fatal("history-only rule must not raise a dormant ask")
	}

	// Control: identical recurrence without the era stamp follows the normal
	// frequency channel and reaches Stable.
	liveEv := make([]entry.Evidence, len(histEv))
	copy(liveEv, histEv)
	for i := range liveEv {
		liveEv[i].Era = ""
	}
	liveRule := &entry.Entry{
		ID: "e-live-rule", Facet: entry.Interaction, Grain: entry.Action,
		Kind: entry.KindRule, Status: entry.Candidate, Origin: entry.Behavior,
		Text:     "synthetic current collaboration rule",
		Evidence: liveEv, First: "2024-01-01", Last: "2024-03-01", Count: 3,
	}
	liveTally := Tally{
		For: []occurrence{
			{ref: "chats/synth-live-1", day: "2024-01-01"},
			{ref: "chats/synth-live-2", day: "2024-02-01"},
			{ref: "chats/synth-live-3", day: "2024-03-01"},
		},
		Days: []string{"2024-01-01", "2024-02-01", "2024-03-01"},
	}
	d2, _ := Settle(&store.State{}, liveRule, liveTally, "2026-12-05")
	if strings.Contains(d2.Why, "history-era settler path") {
		t.Fatalf("live rule must not be blocked by the history-era guard: %q", d2.Why)
	}
	if d2.Status != entry.Stable {
		t.Fatalf("live control rule status = %s why=%q, want stable via frequency", d2.Status, d2.Why)
	}
}

// TestNoteActiveDaysHistoryAware pins active-day history isolation: the
// streaming active-day fold adds live occurrence days but never history days.
func TestNoteActiveDaysHistoryAware(t *testing.T) {
	s := &store.State{
		ActiveDays: []string{"2024-01-01"},
		Entries: map[string]*entry.Entry{
			"e-hist": {
				ID: "e-hist", Grain: entry.Action, First: "2015-01-01",
				Evidence: []entry.Evidence{
					synthHistoryEvidence("2015-02-01"),
					{Source: entry.SrcChat, Ref: "chats/synth-history-3", Day: "2015-03-01", Era: entry.EraHistory},
				},
			},
			"e-live": {
				ID: "e-live", Grain: entry.Action, First: "2024-01-01",
				Evidence: []entry.Evidence{
					{Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2024-02-01", Who: entry.WhoSelf, Role: "user"},
				},
			},
		},
	}
	noteActiveDaysHistoryAware(s, "2026-12-05")
	got := strings.Join(s.ActiveDays, ",")
	if strings.Contains(got, "2015-") {
		t.Fatalf("history days leaked into global ActiveDays: %v", s.ActiveDays)
	}
	if !containsDay(s.ActiveDays, "2024-02-01") {
		t.Fatalf("live occurrence day missing from ActiveDays: %v", s.ActiveDays)
	}
	if !containsDay(s.ActiveDays, "2024-01-01") {
		t.Fatalf("pre-existing active day lost: %v", s.ActiveDays)
	}

	// The streaming Curator method routes through the same predicate on the
	// hot state (no cold store in this minimal state).
	c := &Curator{St: &store.Store{S: s}}
	c.noteActiveDaysStreaming("2026-12-05")
	if strings.Contains(strings.Join(s.ActiveDays, ","), "2015-") {
		t.Fatalf("streaming noteActiveDaysStreaming added history days: %v", s.ActiveDays)
	}
}

func containsDay(days []string, want string) bool {
	for _, d := range days {
		if d == want {
			return true
		}
	}
	return false
}

// TestHistoryEraNonStreamingNoteActiveDays verifies the legacy (non-streaming)
// Curator.noteActiveDays path also excludes era=history days.
func TestHistoryEraNonStreamingNoteActiveDays(t *testing.T) {
	s := &store.State{
		Entries: map[string]*entry.Entry{
			"e-hist": {
				ID: "e-hist", Grain: entry.Action, First: "2015-01-01",
				Evidence: []entry.Evidence{
					synthHistoryEvidence("2015-02-01"),
					{Source: entry.SrcChat, Ref: "chats/synth-history-3", Day: "2015-03-01", Era: entry.EraHistory},
				},
			},
			"e-live": {
				ID: "e-live", Grain: entry.Action, First: "2024-01-01",
				Evidence: []entry.Evidence{
					{Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2024-02-01", Who: entry.WhoSelf, Role: "user"},
				},
			},
		},
	}
	c := &Curator{St: &store.Store{S: s}}
	c.noteActiveDays("2026-12-05")
	joined := strings.Join(s.ActiveDays, ",")
	if strings.Contains(joined, "2015-") {
		t.Fatalf("non-streaming noteActiveDays leaked history days: %v", s.ActiveDays)
	}
	if !containsDay(s.ActiveDays, "2024-02-01") {
		t.Fatalf("live day missing: %v", s.ActiveDays)
	}
}

// TestHistoryEraTallyExcludesHistoryOccurrences covers mixed rule/trait entries and
// Class/Abstract aggregation over history members.
func TestHistoryEraTallyExcludesHistoryOccurrences(t *testing.T) {
	mixedRule := &entry.Entry{
		ID: "e-mixed-rule", Facet: entry.Interaction, Grain: entry.Action,
		Kind: entry.KindRule, Status: entry.Candidate, Origin: entry.Behavior,
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/synth-live", Day: "2024-05-01", Who: entry.WhoSelf, Role: "user"},
			synthHistoryEvidence("2015-01-01"),
			{Source: entry.SrcChat, Ref: "chats/synth-history-2", Day: "2015-02-01", Era: entry.EraHistory},
		},
		First: "2015-01-01", Last: "2024-05-01",
	}
	s := &store.State{Entries: map[string]*entry.Entry{"e-mixed-rule": mixedRule}}
	tl := tally(s, mixedRule)
	if len(tl.For) != 1 || tl.For[0].day != "2024-05-01" {
		t.Fatalf("mixed rule tally.For = %+v, want only the live occurrence", tl.For)
	}
	if len(tl.Days) != 1 || tl.Days[0] != "2024-05-01" {
		t.Fatalf("mixed rule tally.Days = %v, want only the live day", tl.Days)
	}
	// With only one live recurrence (below StableK=2), the legacy Settle must
	// not promote the mixed rule using the history days.
	d, _ := Settle(s, mixedRule, tl, "2026-12-05")
	if d.Status == entry.Stable {
		t.Fatalf("mixed rule promoted to Stable via history days: %+v", d)
	}

	// A mixed live+history TRAIT is filtered the same way: history recurrence
	// days must not count toward its promotion.
	mixedTrait := &entry.Entry{
		ID: "e-mixed-trait", Facet: entry.Persona, Grain: entry.Action,
		Kind: entry.KindTrait, Status: entry.Candidate, Origin: entry.Behavior,
		Type: "opinion",
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/synth-live-t", Day: "2024-06-01", Who: entry.WhoSelf, Role: "user"},
			synthHistoryEvidence("2015-06-01"),
		},
	}
	st := &store.State{Entries: map[string]*entry.Entry{"e-mixed-trait": mixedTrait}}
	tt := tally(st, mixedTrait)
	for _, o := range tt.For {
		if strings.HasPrefix(o.day, "2015-") {
			t.Fatalf("mixed trait tally included history occurrence %+v", o)
		}
	}
	dt, _ := Settle(st, mixedTrait, tt, "2026-12-05")
	if dt.Status == entry.Stable {
		t.Fatalf("mixed trait promoted to Stable via history days: %+v", dt)
	}

	// A Class aggregating a history-only action member must not count the
	// member's historical days toward its tally/promotion.
	histMember := &entry.Entry{
		ID: "e-hist-member", Facet: entry.Interaction, Grain: entry.Action,
		Status: entry.Candidate, Origin: entry.Behavior,
		Evidence: []entry.Evidence{
			synthHistoryEvidence("2016-04-01"),
			{Source: entry.SrcChat, Ref: "chats/synth-history-4", Day: "2016-05-01", Era: entry.EraHistory},
		},
	}
	class := &entry.Entry{
		ID: "e-class", Facet: entry.Interaction, Grain: entry.Class,
		Status: entry.Candidate, Origin: entry.Behavior, Members: []string{"e-hist-member"},
	}
	s2 := &store.State{Entries: map[string]*entry.Entry{
		"e-class":       class,
		"e-hist-member": histMember,
	}}
	tc := tally(s2, class)
	for _, o := range tc.For {
		if strings.HasPrefix(o.day, "2016-") {
			t.Fatalf("class tally included history member occurrence %+v", o)
		}
	}
	for _, d := range tc.Days {
		if strings.HasPrefix(d, "2016-") {
			t.Fatalf("class tally days included history day %s", d)
		}
	}
	dc, _ := Settle(s2, class, tc, "2026-12-05")
	if dc.Status == entry.Stable {
		t.Fatalf("class with only history members promoted to Stable: %+v", dc)
	}
}

// TestHistoryEraPureHistoryBlocksAllLegacyShortcuts verifies the broad gate blocks
// pure-history entries regardless of which legacy promotion shortcut would
// otherwise fire (SelfFact/PersonFact/durable/oneShot/frequency).
func TestHistoryEraPureHistoryBlocksAllLegacyShortcuts(t *testing.T) {
	histQuote := func(day string) entry.Evidence {
		e := synthHistoryEvidence(day)
		e.Quote = "synthetic historical statement carrying enough words"
		return e
	}
	cases := map[string]*entry.Entry{
		"self_fact": {
			ID: "e-h-self", Facet: entry.Persona, Grain: entry.Action, Type: "current_work",
			Status: entry.Candidate, Origin: entry.Behavior,
			Evidence: []entry.Evidence{histQuote("2015-01-01")},
		},
		"one_shot_world": {
			ID: "e-h-one", Facet: entry.World, Grain: entry.Action,
			Status: entry.Candidate, Origin: entry.Behavior,
			Evidence: []entry.Evidence{histQuote("2015-02-01")},
		},
		"durable_rule": {
			ID: "e-h-durable", Facet: entry.Interaction, Grain: entry.Action,
			Kind: entry.KindRule, Status: entry.Candidate, Origin: entry.Behavior,
			Flags:    []string{"durable"},
			Evidence: []entry.Evidence{histQuote("2015-03-01")},
		},
		"frequency_rich": {
			ID: "e-h-freq", Facet: entry.Judgement, Grain: entry.Action,
			Status: entry.Candidate, Origin: entry.Behavior,
			Evidence: []entry.Evidence{
				histQuote("2015-01-01"), histQuote("2015-02-01"), histQuote("2015-03-01"),
				histQuote("2015-04-01"), histQuote("2015-05-01"),
			},
			First: "2015-01-01", Last: "2015-05-01", Count: 5,
		},
	}
	richTally := Tally{
		For: []occurrence{
			{ref: "c1", day: "2015-01-01"}, {ref: "c2", day: "2015-02-01"},
			{ref: "c3", day: "2015-03-01"}, {ref: "c4", day: "2015-04-01"},
			{ref: "c5", day: "2015-05-01"},
		},
		Days: []string{"2015-01-01", "2015-02-01", "2015-03-01", "2015-04-01", "2015-05-01"},
	}
	for name, e := range cases {
		t.Run(name, func(t *testing.T) {
			d, _ := Settle(&store.State{}, e, richTally, "2026-12-05")
			if d.Status != entry.Candidate {
				t.Fatalf("pure-history %s promoted to %s (why=%q)", name, d.Status, d.Why)
			}
			if !strings.Contains(d.Why, "history-era settler path") {
				t.Fatalf("block reason %q must cite history-era settler path", d.Why)
			}
		})
	}
}

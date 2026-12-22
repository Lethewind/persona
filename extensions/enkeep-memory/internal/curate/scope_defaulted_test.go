package curate

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
)

func TestScopeDefaultedAtBirth(t *testing.T) {
	global := []entry.Scope{{Kind: entry.ScopeGlobal}}
	proj := []entry.Scope{{Kind: entry.ScopeProject, Name: "project-x"}}
	obj := []entry.Scope{{Kind: entry.ScopeObject, Name: "build-runner"}}

	cases := []struct {
		name      string
		promptVer string
		facet     entry.Facet
		scope     string
		object    string
		wantScope []entry.Scope
		want      bool
	}{
		{"empty scope on daily/21 defaults", "daily/21", entry.Interaction, "", "", global, true},
		{"blank scope on daily/21 defaults", "daily/21", entry.Interaction, "   ", "", global, true},
		{"always is the only globalScope time word", "daily/21", entry.Interaction, "always", "", global, true},
		{"Always canonicalizes", "daily/21", entry.Interaction, "Always", "", global, true},
		{"tools with object and empty scope anchors object so marker is false", "daily/21", entry.Tools, "", "build-runner", obj, false},
		{"tools with object and always anchors object so marker is false", "daily/21", entry.Tools, "always", "build-runner", obj, false},
		{"tools without object and empty scope defaults global", "daily/21", entry.Tools, "", "", global, true},
		{"non-globalScope time word lasting lands in project so marker is false", "daily/21", entry.Interaction, "lasting", "", []entry.Scope{{Kind: entry.ScopeProject, Name: "lasting"}}, false},
		{"non-globalScope chinese time word lands in project so marker is false", "daily/21", entry.Interaction, "以后", "", []entry.Scope{{Kind: entry.ScopeProject, Name: "以后"}}, false},
		{"explicit global token is not defaulted", "daily/21", entry.Interaction, "global", "", global, false},
		{"chinese explicit global is not defaulted", "daily/21", entry.Interaction, "全局", "", global, false},
		{"all is an explicit cross-place quantifier", "daily/21", entry.Interaction, "all", "", global, false},
		{"concrete project scope is not defaulted", "daily/21", entry.Interaction, "project-x", "", proj, false},
		{"runtime scope is not defaulted", "daily/21", entry.Interaction, "dsh", "", []entry.Scope{{Kind: entry.ScopeRuntime, Name: "dsh"}}, false},
		{"daily/20 empty scope never sets marker", "daily/20", entry.Interaction, "", "", global, false},
		{"daily/20 always never sets marker", "daily/20", entry.Interaction, "always", "", global, false},
		{"future prompt version counts as >= 21", "daily/99", entry.Interaction, "", "", global, true},
		{"malformed prompt version never sets marker", "daily/unknown", entry.Interaction, "", "", global, false},
		{"empty prompt never sets marker", "", entry.Interaction, "", "", global, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scopes := scopesOf(tc.facet, tc.scope, tc.object, nil)
			if !reflect.DeepEqual(scopes, tc.wantScope) {
				t.Fatalf("scopesOf(%s,%q,%q) = %+v, want %+v", tc.facet, tc.scope, tc.object, scopes, tc.wantScope)
			}
			if got := scopeDefaultedAtBirth(tc.promptVer, tc.scope, scopes); got != tc.want {
				t.Fatalf("scopeDefaultedAtBirth(%q,%q,%+v) = %v, want %v", tc.promptVer, tc.scope, scopes, got, tc.want)
			}
		})
	}
	// Rule 1 direct guard: even if a caller passes empty modelScope with non-global scopes, marker is false.
	if scopeDefaultedAtBirth("daily/21", "", obj) {
		t.Fatal("non-global scopes must never yield ScopeDefaulted=true")
	}
	if scopeDefaultedAtBirth("daily/21", "", nil) {
		t.Fatal("nil scopes must never yield ScopeDefaulted=true")
	}
}

func TestScopeDefaultedTimeWordsOverlapOnlyGlobalScope(t *testing.T) {
	// The table holds only words that globalScope maps to ScopeGlobal
	// even though they denote time (currently solely "always").
	if !reflect.DeepEqual(scopeDefaultedTimeWords, []string{"always"}) {
		t.Fatalf("scopeDefaultedTimeWords = %v, want [always]", scopeDefaultedTimeWords)
	}
	for _, w := range scopeDefaultedTimeWords {
		if !globalScope(w) {
			t.Fatalf("time word %q is not classified as globalScope", w)
		}
	}
	for _, explicit := range []string{"global", "全局", "通用", "所有", "所有场景", "所有工作区", "all"} {
		if scopeDefaultedAtBirth("daily/21", explicit, []entry.Scope{{Kind: entry.ScopeGlobal}}) {
			t.Fatalf("explicit global token %q must keep ScopeDefaulted=false", explicit)
		}
	}
}

// TestAccumulateScopesWithDefaultedInvariants pins all three ScopeDefaulted rules on the
// single unified scope+marker accumulation helper (positive and negative cases),
// and verifies the resulting scope union is byte-identical to repeated unionScopes.
func TestAccumulateScopesWithDefaultedInvariants(t *testing.T) {
	g := []entry.Scope{{Kind: entry.ScopeGlobal}}
	pA := []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}}
	pB := []entry.Scope{{Kind: entry.ScopeProject, Name: "project-beta"}}
	pAB := []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}, {Kind: entry.ScopeProject, Name: "project-beta"}}
	obj := []entry.Scope{{Kind: entry.ScopeObject, Name: "build-runner"}}

	cases := []struct {
		name          string
		base          ScopeParty
		others        []ScopeParty
		wantScopes    []entry.Scope
		wantDefaulted bool
	}{
		// Rule 1: no ScopeGlobal -> marker always false.
		{"rule1: concrete scopes only", ScopeParty{Scopes: pA, Defaulted: false}, []ScopeParty{{Scopes: pB, Defaulted: false}}, pAB, false},
		{"rule1: non-global scopes with stray true flag forced false", ScopeParty{Scopes: obj, Defaulted: true}, nil, obj, false},
		{"rule1: empty base and empty others", ScopeParty{}, nil, nil, false},
		{"rule1: concrete base plus empty other", ScopeParty{Scopes: pA}, []ScopeParty{{}}, pA, false},

		// Rule 2: marker follows scopes over the exact same batch of parties.
		{"rule2: project base + defaulted global incoming -> true", ScopeParty{Scopes: pA, Defaulted: false}, []ScopeParty{{Scopes: g, Defaulted: true}}, g, true},
		{"rule2: defaulted global base + concrete project -> true", ScopeParty{Scopes: g, Defaulted: true}, []ScopeParty{{Scopes: pA, Defaulted: false}}, g, true},
		{"rule2: defaulted global base + defaulted global other -> true", ScopeParty{Scopes: g, Defaulted: true}, []ScopeParty{{Scopes: g, Defaulted: true}}, g, true},
		{"rule2: empty base (new abstract) + all defaulted members -> true", ScopeParty{}, []ScopeParty{{Scopes: g, Defaulted: true}, {Scopes: pA, Defaulted: false}}, g, true},
		{"rule2: empty base (new abstract) + one explicit member -> false", ScopeParty{}, []ScopeParty{{Scopes: g, Defaulted: true}, {Scopes: g, Defaulted: false}}, g, false},

		// Rule 3: once false (explicit global), never flips back to true; empty others preserves host marker.
		{"rule3: explicit global base + defaulted global member stays false", ScopeParty{Scopes: g, Defaulted: false}, []ScopeParty{{Scopes: g, Defaulted: true}}, g, false},
		{"rule3: defaulted global base + explicit global other flips false", ScopeParty{Scopes: g, Defaulted: true}, []ScopeParty{{Scopes: g, Defaulted: false}}, g, false},
		{"rule3: defaulted global base + no others (create / all members dropped) keeps true", ScopeParty{Scopes: g, Defaulted: true}, nil, g, true},
		{"rule3: explicit global base + no others keeps false", ScopeParty{Scopes: g, Defaulted: false}, nil, g, false},
		{"rule3: pre-E2 global (Defaulted=false) + defaulted member stays false", ScopeParty{Scopes: g}, []ScopeParty{{Scopes: g, Defaulted: true}}, g, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotScopes, gotDef := accumulateScopesWithDefaulted(tc.base, tc.others...)
			// Verify scope union matches repeated unionScopes byte-for-byte.
			refScopes := tc.base.Scopes
			for _, o := range tc.others {
				refScopes = unionScopes(refScopes, o.Scopes)
			}
			if !reflect.DeepEqual(gotScopes, refScopes) {
				t.Fatalf("scopes = %+v, unionScopes ref = %+v", gotScopes, refScopes)
			}
			if !reflect.DeepEqual(gotScopes, tc.wantScopes) {
				t.Fatalf("scopes = %+v, want %+v", gotScopes, tc.wantScopes)
			}
			if gotDef != tc.wantDefaulted {
				t.Fatalf("defaulted = %v, want %v", gotDef, tc.wantDefaulted)
			}
		})
	}
}

// TestScopeDefaultedAtBirthIntegration drives ingestObservations with a
// Tools+Object scope-less observation, a non-globalScope time-word scope
// ("以后"), and an "always" scope on daily/21, verifying only the defaulted
// global observation produces ScopeDefaulted=true.
func TestScopeDefaultedAtBirthIntegration(t *testing.T) {
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	u := &Unit{
		Ref:    "chats/persona-synth-n1",
		Entity: "chats",
		Day:    "2026-12-06",
		Meta:   kbsrc.Meta{Kind: "assistant", Name: "Synth N1 Chat"},
		Lines: []norm.Line{
			e2Line(1, "Connect to synth-runner through the jump alias only."),
			e2Line(2, "Always rinse the jam pot before boiling a new batch."),
			e2Line(3, "Always stack the heaviest crates at the bottom of a cellar shelf."),
		},
		Who: map[int]string{1: entry.WhoSelf, 2: entry.WhoSelf, 3: entry.WhoSelf},
	}
	d := triage.Decision{Chat: u.Ref, Shown: map[int]bool{1: true, 2: true, 3: true}, Tier: triage.TierOwn}
	b := c.builder(u.Day, []string{"Synth Owner"})
	// Raw daily/21 JSON matching daily.schema.json strictly.
	const raw = `{
  "summary": [],
  "facts": [],
  "mentions": [],
  "assertions": [],
  "observations": [
    {
      "facet": "tools",
      "object": "synth-runner",
      "text": "Connect to synth-runner through the jump alias only.",
      "domain": "work",
      "confidence": "high",
      "scope": "",
      "evidence": [{"n": 1, "quote": "Connect to synth-runner through the jump alias only."}],
      "impact": {"moment": "use_object", "action": "Route connections to synth-runner over the configured jump alias", "object": "synth-runner"}
    },
    {
      "facet": "interaction",
      "text": "Rinse the jam pot before boiling a new batch.",
      "situation": "Boiling a batch of jam",
      "choice": "Rinse the jam pot before boiling a new batch",
      "domain": "work",
      "confidence": "high",
      "scope": "以后",
      "evidence": [{"n": 2, "quote": "rinse the jam pot before boiling a new batch"}],
      "impact": {"moment": "report", "action": "Scrub and rinse the jam pot before every new boil"}
    },
    {
      "facet": "interaction",
      "text": "Stack the heaviest crates at the bottom of every cellar shelf.",
      "situation": "Stocking a cellar shelf",
      "choice": "Put the heaviest crates at the bottom of the cellar shelf",
      "domain": "work",
      "confidence": "high",
      "scope": "always",
      "evidence": [{"n": 3, "quote": "stack the heaviest crates at the bottom of a cellar shelf"}],
      "impact": {"moment": "report", "action": "Place the heaviest crates lowest when stocking cellar shelves"}
    }
  ]
}`
	done := &store.Done{Key: "e2-n1-birth", Step: "daily", Prompt: "daily/21", Ruleset: schema.Ruleset, Day: u.Day}
	run := &store.Run{ID: "e2-n1-birth", Kind: "daily", Counts: map[string]int{}}
	c.ingest(b, u, d, []string{"Synth Owner"}, nil, raw, done, run, nil)

	if len(c.St.S.Rejections) != 0 {
		t.Fatalf("unexpected rejections: %+v", c.St.S.Rejections)
	}
	var gotTool, gotTimeProj, gotAlways *entry.Entry
	for _, e := range c.St.S.Entries {
		switch {
		case e.Facet == entry.Tools:
			gotTool = e
		case e.Facet == entry.Interaction && e.Text == "Rinse the jam pot before boiling a new batch.":
			gotTimeProj = e
		case e.Facet == entry.Interaction && e.Text == "Stack the heaviest crates at the bottom of every cellar shelf.":
			gotAlways = e
		}
	}
	if gotTool == nil || gotTimeProj == nil || gotAlways == nil {
		t.Fatalf("expected Tools, time-word Interaction, and always Interaction entries, got tool=%v timeProj=%v always=%v", gotTool, gotTimeProj, gotAlways)
	}
	if !reflect.DeepEqual(gotTool.Scopes, []entry.Scope{{Kind: entry.ScopeObject, Name: "synth-runner"}}) {
		t.Fatalf("tool scopes = %+v", gotTool.Scopes)
	}
	if gotTool.ScopeDefaulted {
		t.Fatalf("Tools+Object with empty scope must have ScopeDefaulted=false: %+v", gotTool)
	}
	if !reflect.DeepEqual(gotTimeProj.Scopes, []entry.Scope{{Kind: entry.ScopeProject, Name: "以后"}}) {
		t.Fatalf("interaction scopes = %+v", gotTimeProj.Scopes)
	}
	if gotTimeProj.ScopeDefaulted {
		t.Fatalf("scope=\"以后\" without ScopeGlobal must have ScopeDefaulted=false: %+v", gotTimeProj)
	}
	if !reflect.DeepEqual(gotAlways.Scopes, []entry.Scope{{Kind: entry.ScopeGlobal}}) {
		t.Fatalf("always scopes = %+v", gotAlways.Scopes)
	}
	if !gotAlways.ScopeDefaulted {
		t.Fatalf("scope=\"always\" on daily/21 with ScopeGlobal must have ScopeDefaulted=true: %+v", gotAlways)
	}
}

// TestScopeDefaultedPropagationScenarios pins the five concrete ScopeDefaulted
// propagation scenarios:
//  1. Merge + recount: explicit-global memberless class merged into a class with
//     a defaulted-global member keeps ScopeDefaulted=false after recount.
//  2. File into explicit-global class: filing a defaulted-global action into an
//     explicit-global class keeps ScopeDefaulted=false.
//  3. Create new class (newClass / afterWrong + c.create): a freshly created
//     class from a defaulted-global action preserves ScopeDefaulted=true in both
//     state and the EvCreate event even before any member is filed.
//  4. Forget all members (forgetEntries): dropping all members of a
//     defaulted-global class preserves ScopeDefaulted=true (and explicit keeps false).
//  5. Member flips defaulted -> explicit (classNeedsRecount + settleSubset, and
//     streaming classNeedsRecountWithLeaves with cold tallyLeaf): parent Class
//     is detected as needing recount and flips ScopeDefaulted to false.
//     Plus cardDerive preserving an explicit-global host line when merging a
//     defaulted-global member.
func TestScopeDefaultedPropagationScenarios(t *testing.T) {
	global := []entry.Scope{{Kind: entry.ScopeGlobal}}

	t.Run("1_merge_then_recount_keeps_explicit_false", func(t *testing.T) {
		c, _ := newCurator(t, nil, "shadow")
		s := c.St.S
		m1 := &entry.Entry{
			ID: "e2-m1", Facet: entry.Interaction, Grain: entry.Action,
			Text: "defaulted member action", Status: entry.Stable, Count: 1, First: "2026-12-01", Last: "2026-12-01",
			Scopes: global, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-s1", Day: "2026-12-01", N: 1, Quote: "q1"}},
		}
		into := &entry.Entry{
			ID: "e2-into", Facet: entry.Interaction, Grain: entry.Class,
			Text: "defaulted host class", Status: entry.Stable, Count: 1, First: "2026-12-01", Last: "2026-12-01",
			Members: []string{m1.ID}, Scopes: global, ScopeDefaulted: true,
		}
		from := &entry.Entry{
			ID: "e2-from", Facet: entry.Interaction, Grain: entry.Class,
			Text: "explicit memberless class", Status: entry.Stable, Count: 1, First: "2026-11-01", Last: "2026-11-01",
			Scopes: global, ScopeDefaulted: false, // explicit pre-E2 / stated global, no members
		}
		m1.Parent = into.ID
		s.Entries[m1.ID], s.Entries[into.ID], s.Entries[from.ID] = m1, into, from

		if err := c.Merge(from.ID, into.ID, "test merge", "run-1"); err != nil {
			t.Fatalf("Merge: %v", err)
		}
		got := s.Entries[into.ID]
		if !reflect.DeepEqual(got.Scopes, global) {
			t.Fatalf("merged scopes = %+v, want global", got.Scopes)
		}
		if got.ScopeDefaulted {
			t.Fatal("Merge + recount overwrote ScopeDefaulted back to true; explicit from must keep it false")
		}
	})

	t.Run("2_file_defaulted_action_into_explicit_class_stays_false", func(t *testing.T) {
		c, _ := newCurator(t, nil, "shadow")
		s := c.St.S
		cls := &entry.Entry{
			ID: "e2-exp-cls", Facet: entry.Interaction, Grain: entry.Class,
			Text: "explicit self-reported class", Origin: entry.SelfReport, Status: entry.Stable,
			First: "2026-11-01", Last: "2026-11-01", Scopes: global, ScopeDefaulted: false,
		}
		act := &entry.Entry{
			ID: "e2-def-act", Facet: entry.Interaction, Grain: entry.Action,
			Text: "defaulted action", Status: entry.Candidate, First: "2026-12-05", Last: "2026-12-05",
			Scopes: global, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-s1", Day: "2026-12-05", N: 1, Quote: "q2"}},
		}
		s.Entries[cls.ID], s.Entries[act.ID] = cls, act

		if err := c.File(act.ID, cls.ID, "run-2"); err != nil {
			t.Fatalf("File: %v", err)
		}
		if s.Entries[cls.ID].ScopeDefaulted {
			t.Fatal("filing defaulted action into explicit-global class flipped ScopeDefaulted to true")
		}
	})

	t.Run("3_create_and_afterWrong_preserve_defaulted_true", func(t *testing.T) {
		c, _ := newCurator(t, nil, "shadow")
		s := c.St.S
		act := &entry.Entry{
			ID: "e2-new-act", Facet: entry.Interaction, Grain: entry.Action,
			Text: "confirm release plan first", Status: entry.Candidate, First: "2026-12-05", Last: "2026-12-05",
			Scopes: global, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-s1", Day: "2026-12-05", N: 1, Quote: "q3"}},
		}
		s.Entries[act.ID] = act

		// Direct c.create with no members yet (as newClass/afterWrong call before File).
		scopes, def := accumulateScopesWithDefaulted(ScopeParty{Scopes: append([]entry.Scope(nil), act.Scopes...), Defaulted: act.ScopeDefaulted})
		created := c.create(&entry.Entry{
			Facet: act.Facet, Grain: entry.Class, Text: "confirm release plan before shipping",
			Scopes: scopes, ScopeDefaulted: def, OriginVersion: ConsolidatePrompt,
		}, "run-3")
		if !created.ScopeDefaulted {
			t.Fatal("c.create cleared ScopeDefaulted on freshly created memberless class")
		}
		// Verify the EvCreate event also recorded ScopeDefaulted=true.
		evs, err := c.St.Events()
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		foundCreate := false
		for _, ev := range evs {
			if ev.Kind == entry.EvCreate && ev.Entry == created.ID {
				var p entry.EventPatch
				if err := json.Unmarshal(ev.Patch, &p); err != nil {
					t.Fatalf("unmarshal EvCreate patch: %v", err)
				}
				if p.Entry == nil || !p.Entry.ScopeDefaulted {
					t.Fatalf("EvCreate patch lost ScopeDefaulted: %+v", p.Entry)
				}
				foundCreate = true
			}
		}
		if !foundCreate {
			t.Fatal("EvCreate event not found for newly created class")
		}

		// Also exercise newClass and afterWrong end-to-end.
		run := &store.Run{ID: "run-3b", Counts: map[string]int{}}
		byKey := map[string]string{}
		c.newClass(act, &consNew{Key: "k1", Text: "verify release checklist first"}, byKey, run)
		kid := byKey["k1"]
		if kid == "" || !s.Entries[kid].ScopeDefaulted {
			t.Fatalf("newClass class %q lost ScopeDefaulted: %+v", kid, s.Entries[kid])
		}
		wrongCls := &entry.Entry{
			ID: "e2-wrong-cls", Facet: entry.Interaction, Grain: entry.Class,
			Text: "old wrong class", Status: entry.Stable, Scopes: global,
		}
		act2 := &entry.Entry{
			ID: "e2-aw-act", Facet: entry.Interaction, Grain: entry.Action,
			Text: "after wrong defaulted action", Status: entry.Candidate, First: "2026-12-05", Last: "2026-12-05",
			Scopes: global, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-s1", Day: "2026-12-05", N: 2, Quote: "q3b"}},
		}
		s.Entries[wrongCls.ID], s.Entries[act2.ID] = wrongCls, act2
		c.afterWrong(act2, wrongCls, run)
		awID := EntryID(act2.Facet, entry.Class, act2.Text, act2.Person)
		if s.Entries[awID] == nil || !s.Entries[awID].ScopeDefaulted {
			t.Fatalf("afterWrong class %q lost ScopeDefaulted: %+v", awID, s.Entries[awID])
		}
	})

	t.Run("4_forget_all_members_preserves_marker", func(t *testing.T) {
		c, _ := newCurator(t, nil, "shadow")
		s := c.St.S
		mDef := &entry.Entry{
			ID: "e2-fm-def", Facet: entry.Interaction, Grain: entry.Action,
			Text: "member to forget", Origin: entry.Behavior, Status: entry.Stable, First: "2026-12-01", Last: "2026-12-01",
			Scopes: global, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-forget", Day: "2026-12-01", N: 1, Quote: "q4"}},
		}
		clsDef := &entry.Entry{
			ID: "e2-fcls-def", Facet: entry.Interaction, Grain: entry.Class,
			Text: "defaulted class losing all members", Status: entry.Stable, First: "2026-12-01", Last: "2026-12-01",
			Members: []string{mDef.ID}, Scopes: global, ScopeDefaulted: true,
		}
		clsExp := &entry.Entry{
			ID: "e2-fcls-exp", Facet: entry.Interaction, Grain: entry.Class,
			Text: "explicit class losing all members", Status: entry.Stable, First: "2026-12-01", Last: "2026-12-01",
			Members: []string{mDef.ID}, Scopes: global, ScopeDefaulted: false,
		}
		mDef.Parent = clsDef.ID
		s.Entries[mDef.ID], s.Entries[clsDef.ID], s.Entries[clsExp.ID] = mDef, clsDef, clsExp

		c.forgetEntries(func(ref string) bool { return ref == "chats/synth-forget" })
		if len(s.Entries[clsDef.ID].Members) != 0 {
			t.Fatalf("expected all members dropped, got %v", s.Entries[clsDef.ID].Members)
		}
		if !s.Entries[clsDef.ID].ScopeDefaulted {
			t.Fatal("dropping all members from defaulted-global class flipped ScopeDefaulted to false")
		}
		if s.Entries[clsExp.ID].ScopeDefaulted {
			t.Fatal("dropping all members from explicit-global class flipped ScopeDefaulted to true")
		}
	})

	t.Run("5_member_becomes_explicit_triggers_recount_in_settle_and_streaming", func(t *testing.T) {
		c, _ := newCurator(t, nil, "shadow")
		s := c.St.S
		m := &entry.Entry{
			ID: "e2-m-flip", Facet: entry.Interaction, Grain: entry.Action,
			Text: "member that gained explicit global", Status: entry.Stable, Count: 1, Sessions: 1,
			First: "2026-12-01", Last: "2026-12-01", ActiveDays: []string{"2026-12-01"}, Kinds: []string{entry.SrcAssistant},
			Scopes: global, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-s5", Day: "2026-12-01", N: 1, Quote: "q5"}},
		}
		cls := &entry.Entry{
			ID: "e2-cls-flip", Facet: entry.Interaction, Grain: entry.Class,
			Text: "parent class initially defaulted", Status: entry.Stable,
			Members: []string{m.ID}, Scopes: global, ScopeDefaulted: true,
		}
		m.Parent = cls.ID
		s.Entries[m.ID], s.Entries[cls.ID] = m, cls
		recount(s, cls)
		if !cls.ScopeDefaulted {
			t.Fatal("precondition: cls should start with ScopeDefaulted=true")
		}

		// Member receives a same-session sighting with explicit global: Scopes/Count/ActiveDays stay identical,
		// ONLY m.ScopeDefaulted flips true -> false.
		explicitSighting := &entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: m.Text,
			Scopes: global, ScopeDefaulted: false,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/persona-s5", Day: "2026-12-01", N: 1, Quote: "q5"}},
		}
		_ = mergeSightingDelta(m, explicitSighting, "2026-12-01", true)
		if m.ScopeDefaulted {
			t.Fatal("precondition: member should now have ScopeDefaulted=false")
		}

		// 5a. In-memory classNeedsRecount + settleSubset must detect marker change and recount parent.
		tl := tally(s, cls)
		if !classNeedsRecount(s, cls, tl) {
			t.Fatal("classNeedsRecount missed member ScopeDefaulted change")
		}

		// 5b. Streaming cold-tier classNeedsRecountWithLeaves must also detect it via cold tallyLeaf.
		coldState := &store.State{Entries: map[string]*entry.Entry{cls.ID: cls}}
		coldLeaves := map[string]*tallyLeaf{m.ID: makeTallyLeaf(nil, m)}
		if coldLeaves[m.ID].scopeDefaulted {
			t.Fatal("makeTallyLeaf did not preserve scopeDefaulted=false")
		}
		tlCold := tallyWithLeaves(coldState, coldLeaves, cls)
		if !classNeedsRecountWithLeaves(coldState, coldLeaves, cls, tlCold) {
			t.Fatal("classNeedsRecountWithLeaves missed cold member ScopeDefaulted change")
		}

		// Run settleSubset and verify parent class marker flips to false.
		run := &store.Run{ID: "run-5", Counts: map[string]int{}}
		c.settleSubset("2026-12-06", run, nil)
		if s.Entries[cls.ID].ScopeDefaulted {
			t.Fatal("settleSubset did not propagate member explicit global to parent class")
		}
		// After recount, classNeedsRecount must return false (steady state).
		if classNeedsRecount(s, s.Entries[cls.ID], tally(s, s.Entries[cls.ID])) {
			t.Fatal("classNeedsRecount should be false after recount converged")
		}
	})

	t.Run("6_cardDerive_preserves_explicit_global_host", func(t *testing.T) {
		c, _ := newCurator(t, nil, "shadow")
		s := c.St.S
		m := &entry.Entry{
			ID: "e2-card-m", Facet: entry.People, Grain: entry.Action, Person: "person:pa",
			Text: "prefers quince jelly", Status: entry.Stable, First: "2026-12-01", Last: "2026-12-01",
			Scopes: global, ScopeDefaulted: true,
		}
		line := &entry.Entry{
			ID: "e2-card-line", Facet: entry.People, Grain: entry.Class, Person: "person:pa",
			Text: "prefers quince jelly", Status: entry.Stable, First: "2026-11-01", Last: "2026-12-01",
			Members: []string{m.ID}, Scopes: global, ScopeDefaulted: false, // explicit global host
		}
		s.Entries[m.ID], s.Entries[line.ID] = m, line
		got := c.cardDerive(line)
		if got.ScopeDefaulted {
			t.Fatal("cardDerive flipped explicit-global host line to ScopeDefaulted=true")
		}
	})
}

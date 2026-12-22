package curate

// Roster byte-baseline golden test. It builds one mixed synthetic state covering
// the representative roster population matrix — including an active Persona entry
// and curated entries that enter standing:true across old explicit global,
// default-global, Class, and >60-day old Workflow — and renders the HubPageWith
// roster against the pinned golden snapshot. Synthetic English data, offline,
// zero model calls.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func e2BaselineParams() memsrc.Params {
	return memsrc.Params{Contribution: "memory", Limit: 200, ResidentBytes: 16384, AsOfDay: "2026-12-06"}
}

func e2BaselineExtras() []memsrc.Extra {
	return []memsrc.Extra{{
		LedgerItems: []entry.ResidentLedgerItem{{
			ID: "e2b-ledger-1", Kind: "rule", Scope: "global", Polarity: "restrict_or_verify",
			Text: "never water without a full barrel", CompactText: "never water without a full barrel",
			Status: "hard", Origin: "user_authored", HardReason: "user_confirmed", EvidenceCount: 3,
		}},
	}}
}

// e2BaselineRosterState builds the mixed population for the roster baseline:
// old explicit global, default-global, concrete
// project/runtime/object scopes, legacy empty-scope Workflow without Object,
// active entries across all six facets (including active Persona), >60-day old
// entries (including both nil-scope standing and global-scope decayed Workflow),
// curated standing entries across bands, and a people card.
func e2BaselineRosterState() *store.State {
	mk := func(e *entry.Entry) *entry.Entry { return e }
	es := map[string]*entry.Entry{
		// 1. Old explicit global Interaction Class (standing:true via Band 2 Contract).
		"e2b-int-old-global": mk(&entry.Entry{
			ID: "e2b-int-old-global", Facet: entry.Interaction, Grain: entry.Class,
			Text: "sort the seed packets first", Status: entry.Stable, Count: 5,
			Kinds: []string{entry.SrcAssistant, entry.SrcChat},
			First: "2026-10-01", Last: "2026-11-02", Tagged: true, Origin: entry.SelfReport,
			Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting},
			Impact:   entry.Impact{Moment: "every_turn", Action: "sort the seed packets first"},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAbout, Ref: "about/me", Day: "2026-10-01", N: 1,
				Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
				Quote: "sort the seed packets first",
			}},
		}),
		// 2. Default-global Interaction Action (standing:true via Band 0 Hot Slot;
		// TestRosterMarkerInvisibleToWire flips ScopeDefaulted=true).
		"e2b-int-default-global": mk(&entry.Entry{
			ID: "e2b-int-default-global", Facet: entry.Interaction, Grain: entry.Action,
			Text: "always confirm the picnic plan before leaving", Status: entry.Stable, Count: 2,
			Kinds: []string{entry.SrcAssistant},
			First: "2026-12-01", Last: "2026-12-05", Tagged: true, Origin: entry.Behavior,
			Flags:  []string{"durable", "fast_hot:2026-12-05"},
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Impact: entry.Impact{Moment: "every_turn", Action: "confirm the picnic plan before leaving"},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/persona-synth-1", Day: "2026-12-05", N: 1,
				Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
				Authority: entry.AuthDirectSelfStatement, Quote: "confirm the picnic plan before leaving",
			}},
		}),
		// Concrete project scope.
		"e2b-int-project": mk(&entry.Entry{
			ID: "e2b-int-project", Facet: entry.Interaction, Grain: entry.Action,
			Text: "rake the leaves in project-alpha before lunch", Status: entry.Stable, Count: 3,
			First: "2026-11-10", Last: "2026-11-20", Tagged: true, Origin: entry.Behavior,
			Object: "project-alpha",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
			Impact: entry.Impact{Moment: "task_start", Action: "rake the leaves", Object: "project-alpha"},
		}),
		// Concrete runtime scope.
		"e2b-int-runtime": mk(&entry.Entry{
			ID: "e2b-int-runtime", Facet: entry.Interaction, Grain: entry.Action,
			Text: "use the shelfbot runtime for dispatched shelving tasks", Status: entry.Stable, Count: 2,
			First: "2026-11-12", Last: "2026-11-18", Tagged: true, Origin: entry.Behavior,
			Scopes: []entry.Scope{{Kind: entry.ScopeRuntime, Name: "shelfbot"}},
			Impact: entry.Impact{Moment: "dispatch", Action: "use the shelfbot runtime", Object: "shelfbot"},
		}),
		// 3. Active Judgement (standing:true via Band 3 Principle).
		"e2b-judg-active": mk(&entry.Entry{
			ID: "e2b-judg-active", Facet: entry.Judgement, Grain: entry.Action,
			Text: "weigh data quality over quick guesses", Status: entry.Stable, Count: 2,
			Kinds: []string{entry.SrcAssistant},
			First: "2026-11-20", Last: "2026-11-25", Tagged: true, Origin: entry.Behavior,
			Choice:   "audit primary data first",
			Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting, Principle: "favor solid data over hasty guesses"},
			Impact:   entry.Impact{Moment: "ask_user", Action: "audit primary data before proposing options"},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/persona-synth-1", Day: "2026-11-25", N: 2,
				Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
				Authority: entry.AuthDirectSelfStatement, Quote: "audit primary data over quick guesses",
			}},
		}),
		// Old Judgement (>60 days before the fixed as-of day).
		"e2b-judg-old": mk(&entry.Entry{
			ID: "e2b-judg-old", Facet: entry.Judgement, Grain: entry.Action,
			Text: "old September judgement on review speed", Status: entry.Stable, Count: 1,
			First: "2026-09-01", Last: "2026-09-01", Tagged: true, Origin: entry.Behavior,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		}),
		// Legacy empty-scope Workflow WITHOUT Object (non-standing pool).
		"e2b-wf-null-scope-no-object": mk(&entry.Entry{
			ID: "e2b-wf-null-scope-no-object", Facet: entry.Workflow, Grain: entry.Action,
			Text: "the picnic checklist packs cups then napkins", Status: entry.Stable, Count: 4,
			First: "2026-11-20", Last: "2026-11-28", Tagged: true, Origin: entry.Behavior,
			Scopes: nil,
		}),
		// 4. Global Workflow Class with cross-project leverage (standing:true via Band 3 Principle, <60d).
		"e2b-wf-global-class": mk(&entry.Entry{
			ID: "e2b-wf-global-class", Facet: entry.Workflow, Grain: entry.Class,
			Text: "before shipping run full suite", Status: entry.Stable, Count: 6,
			Kinds: []string{entry.SrcAssistant, entry.SrcChat},
			First: "2026-11-25", Last: "2026-12-02", Tagged: true, Origin: entry.Behavior,
			Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting, Principle: "verify builds thoroughly before shipping"},
			Impact:   entry.Impact{Moment: "task_start", Action: "run full verification suite"},
		}),
		// 5. >60-day old legacy nil-scope Workflow without Object (standing:true via Band 3;
		// pins the nil-scope vs global-scope v0.6 classification boundary).
		"e2b-wf-old-null-scope": mk(&entry.Entry{
			ID: "e2b-wf-old-null-scope", Facet: entry.Workflow, Grain: entry.Action,
			Text: "archive quarterly design notes in the shared handbook", Status: entry.Stable, Count: 4,
			Kinds: []string{entry.SrcAbout},
			First: "2026-08-10", Last: "2026-08-15", Tagged: true, Origin: entry.SelfReport,
			Scopes: nil,
		}),
		// >60-day old global Workflow reaching CuratedCandidate and decayed by 60d workflow_policy gate (standing:false).
		"e2b-wf-old": mk(&entry.Entry{
			ID: "e2b-wf-old", Facet: entry.Workflow, Grain: entry.Action,
			Text: "quarterly roadmap reviews include milestone risk tables", Status: entry.Stable, Count: 3,
			Kinds: []string{entry.SrcAbout},
			First: "2026-08-10", Last: "2026-08-15", Tagged: true, Origin: entry.SelfReport,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		}),
		// Project-scoped Workflow with Object.
		"e2b-wf-project": mk(&entry.Entry{
			ID: "e2b-wf-project", Facet: entry.Workflow, Grain: entry.Action,
			Text: "project-beta picnics use the north lawn", Status: entry.Stable, Count: 3,
			First: "2026-11-15", Last: "2026-11-22", Tagged: true, Origin: entry.Behavior,
			Object: "project-beta",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-beta"}},
			Impact: entry.Impact{Moment: "task_start", Action: "use the north lawn", Object: "project-beta"},
		}),
		// Active Tools with object scope.
		"e2b-tools-object": mk(&entry.Entry{
			ID: "e2b-tools-object", Facet: entry.Tools, Grain: entry.Action,
			Text: "reach the potting bench through the side alley", Status: entry.Stable, Count: 3,
			First: "2026-11-25", Last: "2026-11-30", Tagged: true, Origin: entry.Behavior,
			Object: "potting-bench",
			Scopes: []entry.Scope{{Kind: entry.ScopeObject, Name: "potting-bench"}},
			Impact: entry.Impact{Moment: "use_object", Action: "reach via the side alley", Object: "potting-bench"},
		}),
		// Active World fact with hardcoded global.
		"e2b-world-fact": mk(&entry.Entry{
			ID: "e2b-world-fact", Facet: entry.World, Grain: entry.Action, Type: "status",
			Text: "the garden shed belongs to the allotment club", Status: entry.Stable, Count: 1,
			First: "2026-11-27", Last: "2026-11-29", Tagged: true, Origin: entry.Behavior,
			Subject: "garden-shed", Target: "allotment-club",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		}),
		// Active people card.
		"e2b-person-card": mk(&entry.Entry{
			ID: "e2b-person-card", Facet: entry.People, Grain: entry.Action,
			Text: "Kappa Samplo prefers mail summaries", Status: entry.Stable, Count: 1,
			First: "2026-11-26", Last: "2026-11-27", Tagged: true, Origin: entry.Behavior,
			Person: "person:pa", Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		}),
		// 6. Active Persona (standing:true via Band 1B Profile).
		"e2b-persona-active": mk(&entry.Entry{
			ID: "e2b-persona-active", Facet: entry.Persona, Grain: entry.Action,
			Text: "prefers labeled jars on the pantry shelf", Status: entry.Stable, Count: 2,
			Kinds: []string{entry.SrcAssistant},
			First: "2026-11-10", Last: "2026-11-28", Tagged: true, Origin: entry.Behavior,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Impact: entry.Impact{Moment: "every_turn", Action: "keep labeled jars on the pantry shelf"},
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant, Ref: "chats/persona-synth-1", Day: "2026-11-28", N: 1,
				Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
				Authority: entry.AuthDirectSelfStatement, Quote: "labeled jars on the pantry shelf help",
			}},
		}),
		// Filtered candidate / dormant to pin pool filtering.
		"e2b-persona-cand": mk(&entry.Entry{
			ID: "e2b-persona-cand", Facet: entry.Persona, Grain: entry.Action,
			Text: "synthetic persona candidate", Status: entry.Candidate, Count: 1,
			Last: "2026-11-20", Tagged: true, Origin: entry.Behavior,
		}),
		"e2b-judg-dorm": mk(&entry.Entry{
			ID: "e2b-judg-dorm", Facet: entry.Judgement, Grain: entry.Action,
			Text: "dormant old judgement", Status: entry.Dormant, Count: 1,
			Last: "2026-08-01", Tagged: true, Origin: entry.Behavior,
		}),
	}
	return &store.State{
		Entries: es,
		Contacts: map[string]*entry.Contact{
			"person:pa": {Person: "person:pa", Name: "Kappa Samplo"},
		},
	}
}

func TestRosterBaselineGolden(t *testing.T) {
	t.Setenv("ENKEEP_LEDGER_RECALL_TIER1", "0")
	memsrc.ClearPagePoolCache()
	res, _, err := memsrc.HubPageWith(e2BaselineRosterState(), nil, e2BaselineExtras(), e2BaselineParams())
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]memsrc.Entry{}
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	// Verify baseline population coverage: active Persona + >=4 curated standing
	// entries (old explicit global, default-global, Class, >60d old Workflow) + ledger,
	// while >60d global Workflow decays out of standing and Candidate/Dormant stay filtered.
	wantStanding := []string{
		"e2b-ledger-1",
		"e2b-int-old-global",
		"e2b-int-default-global",
		"e2b-wf-global-class",
		"e2b-wf-old-null-scope",
		"e2b-judg-active",
		"e2b-persona-active",
	}
	for _, id := range wantStanding {
		e, ok := byID[id]
		if !ok || !e.Standing {
			t.Fatalf("expected %s to stand in roster, got present=%v entry=%+v", id, ok, e)
		}
	}
	if byID["e2b-persona-active"].Facet != "persona" || byID["e2b-persona-active"].Status != "active" {
		t.Fatalf("expected active persona entry, got %+v", byID["e2b-persona-active"])
	}
	if e, ok := byID["e2b-wf-old"]; !ok || e.Standing {
		t.Fatalf("expected >60d global workflow e2b-wf-old present with standing=false, got present=%v entry=%+v", ok, e)
	}
	for _, dropped := range []string{"e2b-persona-cand", "e2b-judg-dorm"} {
		if _, ok := byID[dropped]; ok {
			t.Fatalf("expected %s to be filtered from roster", dropped)
		}
	}

	got, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	goldenPath := filepath.Join("testdata", "e2_roster_baseline.json")
	want, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("missing golden: %v", err)
	}
	if string(want) != string(got) {
		t.Fatalf("roster baseline mismatch (got %d bytes, want %d bytes)", len(got), len(want))
	}
}

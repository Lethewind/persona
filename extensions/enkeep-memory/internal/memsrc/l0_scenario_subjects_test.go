package memsrc

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func setL0ScenarioTier1(t *testing.T, enabled bool) {
	t.Helper()
	value := "0"
	if enabled {
		value = "1"
	}
	t.Setenv(ledger.RecallTier1Env, value)
	t.Setenv(ledger.RecallEligibleEnv, value)
}

func l0ScenarioSubjectBytes(t *testing.T, subjects []string) string {
	t.Helper()
	b, err := json.Marshal(subjects)
	if err != nil {
		t.Fatalf("marshal subjects: %v", err)
	}
	return string(b)
}

func l0ScenarioEntry(facet entry.Facet, flags ...string) *entry.Entry {
	return &entry.Entry{
		ID:     "e-l0-scenario",
		Facet:  facet,
		Status: entry.Stable,
		Flags:  flags,
	}
}

func TestL0ScenarioFlagsReachSubjectsForWorkflowAndJudgement(t *testing.T) {
	setL0ScenarioTier1(t, true)
	for _, facet := range []entry.Facet{entry.Workflow, entry.Judgement} {
		for _, code := range entry.Scenarios {
			t.Run(string(facet)+"/"+code, func(t *testing.T) {
				// These are unposted L0 entries: no ledger reference and not KindRules.
				e := l0ScenarioEntry(facet, entry.FlagScenarioPrefix+code)
				if e.LedgerRef != "" {
					t.Fatalf("test entry unexpectedly posted to a ledger")
				}
				if kind := entry.KindOf(e); kind != entry.KindUnderstanding {
					t.Fatalf("KindOf = %q, want %q", kind, entry.KindUnderstanding)
				}
				st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
				got := Subjects(st, e)
				if len(got) > MaxSubjects {
					t.Fatalf("subjects length = %d, want <= %d", len(got), MaxSubjects)
				}
				for _, want := range entry.ScenarioSubjects([]string{code}) {
					if !slices.Contains(got, want) {
						t.Errorf("subjects %v missing scenario word %q", got, want)
					}
				}
			})
		}
	}
}

func TestL0ScenarioFlagsDoNotChangeSubjectsWhenTier1Off(t *testing.T) {
	setL0ScenarioTier1(t, false)
	for _, facet := range []entry.Facet{entry.Workflow, entry.Judgement} {
		e := l0ScenarioEntry(facet, "durable")
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		before := l0ScenarioSubjectBytes(t, Subjects(st, e))

		e.Flags = append(e.Flags,
			entry.FlagScenarioPrefix+entry.ScenarioReport,
			entry.FlagScenarioPrefix+entry.ScenarioVerifyGate)
		after := l0ScenarioSubjectBytes(t, Subjects(st, e))
		if before != after {
			t.Errorf("%s subjects changed with tier1 off:\nbefore=%s\nafter =%s", facet, before, after)
		}
	}
}

func TestL0ScenarioFlagsDoNotChangeStandingSubjects(t *testing.T) {
	setL0ScenarioTier1(t, true)
	for _, facet := range []entry.Facet{entry.Workflow, entry.Judgement} {
		e := l0ScenarioEntry(facet)
		st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
		before := l0ScenarioSubjectBytes(t, subjects(st, e, false))

		e.Flags = []string{entry.FlagScenarioPrefix + entry.ScenarioCodeReview}
		after := l0ScenarioSubjectBytes(t, subjects(st, e, false))
		if before != after {
			t.Errorf("%s standing subjects changed:\nbefore=%s\nafter =%s", facet, before, after)
		}
		if slices.Contains(subjects(st, e, false), "评审") {
			t.Errorf("%s standing projection consumed scenario words: %v", facet, subjects(st, e, false))
		}
	}
}

func TestL0ScenarioSubjectsPreserveProjectScopeSlot(t *testing.T) {
	setL0ScenarioTier1(t, true)
	scopes := []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}}
	for i := 0; i < 13; i++ {
		scopes = append(scopes, entry.Scope{
			Kind: entry.ScopeObject,
			Name: fmt.Sprintf("synthetic-object-%02d", i),
		})
	}
	e := l0ScenarioEntry(entry.Workflow,
		entry.FlagScenarioPrefix+entry.ScenarioCodeReview,
		entry.FlagScenarioPrefix+entry.ScenarioSchedule)
	e.Scopes = scopes
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}

	got := Subjects(st, e)
	projectScope := ProjectScopeSubject("amber-kiln")
	if projectScope == "" {
		t.Fatal("invalid synthetic project scope")
	}
	if !slices.Contains(got, projectScope) {
		t.Fatalf("subjects %v lost reserved project scope %q", got, projectScope)
	}
	if !slices.Contains(got, "评审") {
		t.Errorf("scenario word did not enter an ordinary subject slot: %v", got)
	}
	if len(got) > MaxSubjects {
		t.Fatalf("subjects length = %d, want <= %d", len(got), MaxSubjects)
	}
}

func TestL0ScenarioFlagsChangeSmallStateFingerprint(t *testing.T) {
	e := l0ScenarioEntry(entry.Judgement, "durable")
	st := &store.State{Entries: map[string]*entry.Entry{e.ID: e}}
	before := smallStateFingerprint(st)

	e.Flags = append(e.Flags, entry.FlagScenarioPrefix+entry.ScenarioReport)
	after := smallStateFingerprint(st)
	if before == after {
		t.Fatalf("small-state fingerprint did not change after scenario flag: %d", before)
	}

	e.Flags = []string{"durable"}
	if restored := smallStateFingerprint(st); restored != before {
		t.Fatalf("fingerprint after restoring flags = %d, want %d", restored, before)
	}
}

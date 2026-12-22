package memsrc

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestScopeProjectExportAndSlotReservation verifies project-scope subject export and slot reservation:
//   - Ordinary ScopeProject entries and project-scoped ledger rules emit normalized "scope:project:<slug>"
//     (matching Hub normalizeRecallProject) while preserving the bare project name subject.
//   - collectBoundedSubjects reserves 1 slot for "scope:project:<slug>" so 16+ other entity subjects never crowd it out.
func TestScopeProjectExportAndSlotReservation(t *testing.T) {
	// 1. Direct collectBoundedSubjects reservation test with 18 entity subjects + 1 scope:project tag.
	crowded := make([]string, 0, 18)
	for i := 0; i < 18; i++ {
		crowded = append(crowded, fmt.Sprintf("entity-name-%02d", i))
	}
	got := collectBoundedSubjects(crowded, []string{"scope:project:Alpha-Service"})
	if len(got) != MaxSubjects {
		t.Fatalf("collectBoundedSubjects len = %d, want %d: %v", len(got), MaxSubjects, got)
	}
	if !slices.Contains(got, "scope:project:alpha-service") {
		t.Fatalf("collectBoundedSubjects dropped reserved scope:project tag: %v", got)
	}
	for _, s := range got {
		if len(s) > MaxSubject {
			t.Fatalf("subject %q exceeded %d bytes", s, MaxSubject)
		}
	}

	// 2. Ordinary Entry with ScopeProject ("Project:Demo-App" and crowded aliases) preserves bare name & scope tag.
	st := &store.State{
		Entries: map[string]*entry.Entry{},
		Contacts: map[string]*entry.Contact{
			"person:p1": {
				Person:  "person:p1",
				Name:    "Kappa Mockel",
				Aliases: []string{"al1", "al2", "al3", "al4", "al5", "al6", "al7", "al8", "al9", "al10", "al11", "al12", "al13", "al14", "al15"},
			},
		},
	}
	crowdedEntry := &entry.Entry{
		ID:     "i-proj-crowd",
		Facet:  entry.Interaction,
		Status: entry.Stable,
		Text:   "Always run integration tests before tagging releases in Demo-App.",
		Person: "person:p1",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project:Demo-App"}},
		Last:   "2026-11-20",
		Tagged: true,
	}
	subjsCrowded := Subjects(st, crowdedEntry)
	if len(subjsCrowded) != MaxSubjects {
		t.Fatalf("crowded entry subjects len = %d, want %d: %v", len(subjsCrowded), MaxSubjects, subjsCrowded)
	}
	if !slices.Contains(subjsCrowded, "scope:project:demo-app") {
		t.Fatalf("crowded entry missing reserved scope:project:demo-app: %v", subjsCrowded)
	}

	normalEntry := &entry.Entry{
		ID:     "i-proj-norm",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Text:   "Use trunk-based flow in Orbital-Kit.",
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "  Orbital-Kit  "}},
		Last:   "2026-11-20",
		Tagged: true,
	}
	subjsNorm := Subjects(st, normalEntry)
	if !slices.Contains(subjsNorm, "Orbital-Kit") || !slices.Contains(subjsNorm, "scope:project:orbital-kit") {
		t.Fatalf("normal entry must keep bare name and normalized scope:project:<slug>, got %v", subjsNorm)
	}

	// 3. Ledger rule with Scope="project:Phoenix-API" and 16 pre-existing subjects still exports scope:project:phoenix-api.
	st.Entries[normalEntry.ID] = normalEntry
	lrSubjs := make([]string, 0, 16)
	for i := 0; i < 16; i++ {
		lrSubjs = append(lrSubjs, fmt.Sprintf("topic-tag-%02d", i))
	}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID:             "lr-proj-crowd",
				Kind:           entry.LedgerKindRule,
				Scope:          "project:Phoenix-API",
				Text:           "Run schema diff before deploying Phoenix-API.",
				Status:         entry.LedgerStatusActive,
				Subjects:       lrSubjs,
				LastEvidenceAt: "2026-11-20",
			},
			{
				ID:             "lr-proj-norm",
				Kind:           entry.LedgerKindRule,
				Scope:          "project:Nova-Core",
				Text:           "Verify migrations before Nova-Core rollout.",
				Status:         entry.LedgerStatusActive,
				LastEvidenceAt: "2026-11-20",
			},
		},
	}}
	res, _, err := PageWith(st, nil, extras, Params{Contribution: "memory", Limit: 50, AsOfDay: "2026-11-21"})
	if err != nil {
		t.Fatalf("PageWith: %v", err)
	}
	byID := map[string]Entry{}
	for _, x := range res.Entries {
		byID[x.ID] = x
	}
	lc := byID["lr-proj-crowd"]
	if len(lc.Subjects) != MaxSubjects || !slices.Contains(lc.Subjects, "scope:project:phoenix-api") {
		t.Fatalf("crowded ledger rule subjects = %v (want len=%d containing scope:project:phoenix-api)", lc.Subjects, MaxSubjects)
	}
	ln := byID["lr-proj-norm"]
	if !slices.Contains(ln.Subjects, "Nova-Core") || !slices.Contains(ln.Subjects, "scope:project:nova-core") {
		t.Fatalf("normal ledger rule subjects = %v (want both bare Nova-Core and scope:project:nova-core)", ln.Subjects)
	}
	// Wire JSON must never emit a "triggers" key, and legacy payloads with "triggers" unmarshal cleanly.
	rawWire, err := json.Marshal(ln)
	if err != nil {
		t.Fatalf("marshal wire entry: %v", err)
	}
	if strings.Contains(string(rawWire), `"triggers"`) {
		t.Fatalf("wire entry unexpectedly emitted triggers key: %s", rawWire)
	}
	legacyWire := `{"id":"lr-proj-norm","text":"Verify migrations before Nova-Core rollout.","status":"active","subjects":["Nova-Core","scope:project:nova-core"],"triggers":{"v":1,"priority":800,"clauses":[{"all":["rollout"]}]}}`
	var decoded Entry
	if err := json.Unmarshal([]byte(legacyWire), &decoded); err != nil {
		t.Fatalf("wire entry failed to ignore residual triggers key: %v", err)
	}
	if decoded.ID != "lr-proj-norm" || !slices.Contains(decoded.Subjects, "scope:project:nova-core") {
		t.Fatalf("decoded wire entry lost fields: %+v", decoded)
	}
}

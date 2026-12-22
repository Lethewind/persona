package overview

// Third pre-change baseline for internal/overview, recorded on the unmodified
// implementation: the monthly lifecycle rules that the second baseline does not
// reach. A drifting pattern that no longer passes the gate is retired after its
// second drifting month, one in its first drifting month keeps counting, and a
// used project-bound pattern whose projects have been quiet for ninety days is
// era-closed. Synthetic English fixtures only, zero real model calls.

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

type overviewDriftBaselineSnapshot struct {
	Patterns []*Pattern          `json:"patterns"`
	Counts   map[string]int      `json:"counts"`
	Changed  []string            `json:"changed"`
	Calls    []extraBaselineCall `json:"calls"`
}

func driftBaselineMonthlyState() (*store.State, *State) {
	d1 := action("xd1", entry.Interaction, "ProjectAlpha", entry.SrcAssistant, "2026-11-10", "summarize open risks")
	d2 := action("xd2", entry.Judgement, "ProjectBeta", entry.SrcAsk, "2026-11-18", "trial the change on one host")
	q1 := action("xq1", entry.Interaction, "ProjectDelta", entry.SrcAssistant, "2026-07-01", "ask for the ticket first")
	q2 := action("xq2", entry.Interaction, "ProjectDelta", entry.SrcAsk, "2026-07-09", "link the ticket before edits")
	q3 := action("xq3", entry.Interaction, "ProjectEpsilon", entry.SrcChat, "2026-07-15", "ticket reference before work")
	st := state(d1, d2, q1, q2, q3)
	s := newState()
	s.Patterns["ov:x-drift-2"] = &Pattern{
		ID: "ov:x-drift-2", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Drifting, DriftMonths: 1,
		Text: "Summarize open risks first", EvidenceIDs: []string{"xd1"}, Created: "2026-09-01T00:00:00Z",
	}
	s.Patterns["ov:x-drift-3"] = &Pattern{
		ID: "ov:x-drift-3", Facet: string(entry.Judgement), Kind: KindPrinciple, Lifecycle: Drifting,
		Text: "Trials on one host first", DefaultContrast: "Change every host", EvidenceIDs: []string{"xd2"},
		Created: "2026-09-01T00:00:00Z",
	}
	s.Patterns["ov:x-era"] = &Pattern{
		ID: "ov:x-era", Facet: string(entry.Interaction), Kind: KindContract, Lifecycle: Core,
		Text: "Ask for the ticket before work", Situation: "Starting work", Choice: "Ask for the ticket",
		EvidenceIDs: []string{"xq1", "xq2", "xq3"}, Created: "2026-07-20T00:00:00Z",
	}
	return st, s
}

func TestApplicabilityMergeOverviewBaselineDriftGolden(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	st, s := driftBaselineMonthlyState()
	m := &extraBaselineModel{noReconcile: true}
	r := &Runner{M: m, Lang: "en", Now: func() time.Time { return fixedNow }}
	run, err := r.Monthly(context.Background(), st, s, "2026-11", "2026-12-01")
	if err != nil {
		t.Fatalf("Monthly: %v", err)
	}
	changed := append([]string(nil), run.Changed...)
	sort.Strings(changed)
	snap := overviewDriftBaselineSnapshot{Patterns: sortedBaselinePatterns(s), Counts: run.Counts,
		Changed: changed, Calls: m.sortedCalls()}
	got, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	emitOrCompareExtraBaseline(t, "overview_drift", filepath.Join("testdata", "applicability_merge_overview_drift_baseline.json"), got)
}

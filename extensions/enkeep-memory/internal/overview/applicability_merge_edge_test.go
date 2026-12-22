package overview

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// reworkUsedPilot runs the legacy weekly pass over the shared fixture and
// returns the cross-project pilot pattern, which the legacy gate puts in use.
func reworkUsedPilot(t *testing.T) (*store.State, *State, *Pattern) {
	t.Helper()
	t.Setenv(ApplicabilityMergeEnv, "")
	st := fixture()
	s := newState()
	if _, err := runner(&fakeModel{}).Weekly(context.Background(), st, s, "2026-W47", ""); err != nil {
		t.Fatal(err)
	}
	p := byText(s, "tries a small pilot before any rollout")
	if p == nil || !p.Used() {
		t.Fatalf("fixture pattern is not in use: %+v", p)
	}
	return st, s, p
}

// Every evidence entry of a used pattern merged into another live class: the
// refresh follows the merge before deciding the evidence is gone, in every mode.
func TestApplicabilityMergeRefreshFollowsMergesBeforeGone(t *testing.T) {
	got := map[string]string{}
	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		st, s, p := reworkUsedPilot(t)
		merged := &entry.Entry{ID: "cmerged", Facet: entry.Judgement, Grain: entry.Class, Text: "pilot merged class",
			Situation: "situation pilot merged", Choice: "choice pilot merged", Status: entry.Stable, Origin: entry.Behavior,
			Tagged: true, Count: 4}
		for _, id := range p.EvidenceIDs {
			e := st.Entries[id]
			for _, m := range e.Members {
				if !slices.Contains(merged.Members, m) {
					merged.Members = append(merged.Members, m)
				}
			}
			if merged.First == "" || e.First < merged.First {
				merged.First = e.First
			}
			if e.Last > merged.Last {
				merged.Last = e.Last
			}
			e.MergedInto = merged.ID
		}
		st.Entries[merged.ID] = merged
		RefreshWithOptions(st, s, now, RefreshOptions{ApplicabilityMerge: mode, StateDir: t.TempDir()})
		got[mode] = p.Lifecycle
	}
	if got[ApplicabilityMergeOff] != Core {
		t.Fatalf("off: merged-evidence pattern lifecycle = %q, want core", got[ApplicabilityMergeOff])
	}
	if got[ApplicabilityMergeOn] != got[ApplicabilityMergeOff] {
		t.Fatalf("on: merged-evidence pattern lifecycle = %q, off = %q", got[ApplicabilityMergeOn], got[ApplicabilityMergeOff])
	}
}

// A user marks one evidence entry of a used pattern wrong, so the legacy gate
// fails: the pattern leaves the exits in every mode, and marking it right again
// restores it; on and off end in the same state at every step.
func TestApplicabilityMergeRefreshUserMarkWrongRoundTrip(t *testing.T) {
	type step struct{ lifecycle, withdrawn string }
	got := map[string][]step{}
	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeOn} {
		st, s, p := reworkUsedPilot(t)
		opts := RefreshOptions{ApplicabilityMerge: mode, StateDir: t.TempDir()}
		RefreshWithOptions(st, s, now, opts)
		st.Entries["cb"].Verdicts = append(st.Entries["cb"].Verdicts, entry.Verdict{Mark: "wrong", By: "user"})
		RefreshWithOptions(st, s, now, opts)
		got[mode] = append(got[mode], step{p.Lifecycle, p.Withdrawn})
		st.Entries["cb"].Verdicts = append(st.Entries["cb"].Verdicts, entry.Verdict{Mark: "right", By: "user"})
		RefreshWithOptions(st, s, now, opts)
		got[mode] = append(got[mode], step{p.Lifecycle, p.Withdrawn})
	}
	off, on := got[ApplicabilityMergeOff], got[ApplicabilityMergeOn]
	if off[0].lifecycle != Candidate || off[0].withdrawn != Core {
		t.Fatalf("off after wrong: %+v", off[0])
	}
	if off[1].lifecycle != Core || off[1].withdrawn != "" {
		t.Fatalf("off after right: %+v", off[1])
	}
	if !slices.Equal(on, off) {
		t.Fatalf("on round trip %+v differs from off %+v", on, off)
	}
}

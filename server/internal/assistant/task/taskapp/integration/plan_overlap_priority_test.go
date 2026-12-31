package integration_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchmatch"
	"pgregory.net/rapid"
)

type overlapPriorityStep struct {
	confirmed bool
	covered   bool
}

// referenceOverlapPriority is deliberately independent of the production accumulation rules: it scans the
// generated sequence twice and derives the expected primary and additional set directly from coverage.
func referenceOverlapPriority(steps []overlapPriorityStep) (primary int, confirmed bool, additional []int) {
	for i, step := range steps {
		if step.confirmed {
			return i, true, nil
		}
	}
	primary = -1
	for i, step := range steps {
		if !step.covered {
			primary = i
			break
		}
	}
	if primary < 0 && len(steps) > 0 {
		primary = 0
	}
	for i, step := range steps {
		if i != primary && !step.confirmed {
			additional = append(additional, i)
		}
	}
	return primary, false, additional
}

func TestOverlapPriorityRapidMatchesIndependentOracle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 12).Draw(rt, "count")
		steps := rapid.SliceOfN(rapid.Custom(func(rt *rapid.T) overlapPriorityStep {
			return overlapPriorityStep{confirmed: rapid.Bool().Draw(rt, "confirmed"), covered: rapid.Bool().Draw(rt, "covered")}
		}), count, count).Draw(rt, "steps")
		priority := dispatchmatch.NewOverlapCandidatePriority()
		for i, step := range steps {
			if step.confirmed {
				priority.Confirm(i)
			} else {
				priority.Add(i, "todo_candidate", step.covered)
			}
		}
		primary, confirmed, ok := priority.Winner()
		wantPrimary, wantConfirmed, wantAdditional := referenceOverlapPriority(steps)
		if ok != (wantPrimary >= 0) || primary != wantPrimary || confirmed != wantConfirmed || !slices.Equal(priority.Additional(), wantAdditional) {
			rt.Fatalf("steps=%+v: got primary=%d confirmed=%v ok=%v additional=%v; want primary=%d confirmed=%v additional=%v",
				steps, primary, confirmed, ok, priority.Additional(), wantPrimary, wantConfirmed, wantAdditional)
		}
	})
}

func TestOverlapPriorityRecordedCoveredPrecedenceExample(t *testing.T) {
	steps := []overlapPriorityStep{{covered: true}, {}, {covered: true}, {}}
	priority := dispatchmatch.NewOverlapCandidatePriority()
	for i, step := range steps {
		priority.Add(i, "todo_candidate", step.covered)
	}
	primary, confirmed, ok := priority.Winner()
	if !ok || confirmed || primary != 1 || !reflect.DeepEqual(priority.Additional(), []int{0, 2, 3}) {
		t.Fatalf("primary=%d confirmed=%v ok=%v additional=%v, want uncovered primary 1 and all other candidates retained",
			primary, confirmed, ok, priority.Additional())
	}
}

func TestOverlapPriorityRecordedConfirmedAfterSuspectedExample(t *testing.T) {
	priority := dispatchmatch.NewOverlapCandidatePriority()
	priority.Add(0, "todo_suspected", false)
	priority.Confirm(1)
	primary, confirmed, ok := priority.Winner()
	if !ok || !confirmed || primary != 1 || len(priority.Additional()) != 0 || len(priority.AdditionalIDs()) != 0 {
		t.Fatalf("confirmed winner=%d confirmed=%v ok=%v additional=%v ids=%v",
			primary, confirmed, ok, priority.Additional(), priority.AdditionalIDs())
	}
}

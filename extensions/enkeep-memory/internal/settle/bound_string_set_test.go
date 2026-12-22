package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestBoundStringSetSliceBindingAndEmptyMainFallback(t *testing.T) {
	kp1 := []string{"alpha", "beta"}
	bkp := BindKnownProjectSet(kp1)
	if got, ok := bkp.Lookup(kp1); !ok || !got["alpha"] || !got["beta"] {
		t.Fatalf("bound lookup failed for original slice: ok=%v got=%+v", ok, got)
	}
	kp2 := []string{"alpha", "gamma"} // same length, different backing array
	if _, ok := bkp.Lookup(kp2); ok {
		t.Fatalf("bound lookup must reject replaced same-length slice")
	}
	if _, ok := bkp.Lookup(kp1[:1]); ok {
		t.Fatalf("bound lookup must reject resliced header")
	}
	if _, ok := (BoundStringSet{}).Lookup(kp1); ok {
		t.Fatalf("zero BoundStringSet must never match")
	}

	// Empty / nil / whitespace-only MainSpaceNames must always fall back to ["main"],
	// matching mainSpaceNameSet.
	for name, list := range map[string][]string{
		"nil":        nil,
		"empty":      {},
		"whitespace": {" ", "\t"},
	} {
		bms := BindMainSpaceNameSet(list)
		got, ok := bms.Lookup(list)
		if !ok || !got[defaultMainSpace] || len(got) != 1 {
			t.Fatalf("%s: want fallback {main: true}, ok=%v got=%+v", name, ok, got)
		}
	}
	// nil vs non-nil empty slices must not cross-match headers.
	if _, ok := BindMainSpaceNameSet(nil).Lookup([]string{}); ok {
		t.Fatalf("nil-bound set must not match non-nil empty slice")
	}

	// ComputeApplicability directly with stale BoundStringSet must ignore stale cache.
	in := ApplicabilityInput{
		ID:               "synth-direct-stale",
		KnownProjects:    []string{"old-proj"},
		KnownProjectSet:  BindKnownProjectSet([]string{"old-proj"}),
		MainSpaceNames:   []string{"main"},
		MainSpaceNameSet: BindMainSpaceNameSet([]string{"main"}),
		Scopes:           []entry.Scope{{Kind: entry.ScopeProject, Name: "fresh-proj"}},
		Evidence: []entry.Evidence{{
			Day:          "2026-12-01",
			Source:       entry.SrcAssistant,
			Ref:          "chats/synth-direct",
			Space:        "lobby",
			SessionClass: entry.SessionDirectHuman,
			Role:         "user",
		}},
	}
	in.KnownProjects = []string{"fresh-proj"}
	in.MainSpaceNames = []string{"lobby"}
	app := ComputeApplicability(in)
	if app.Place.Value != TriLimited || len(app.Place.LimitedTo) == 0 || app.Place.LimitedTo[0].Project != "fresh-proj" {
		t.Fatalf("ComputeApplicability ignored replaced KnownProjects: %+v", app.Place)
	}
	if len(app.Place.UsedAt) == 0 || app.Place.UsedAt[0].Space != "" {
		t.Fatalf("ComputeApplicability ignored replaced MainSpaceNames: UsedAt=%+v", app.Place.UsedAt)
	}
}

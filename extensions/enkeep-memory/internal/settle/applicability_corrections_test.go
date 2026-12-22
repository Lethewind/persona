package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// assertNoContradictions pins the global state invariants that must hold after
// EVERY possible correction sequence on both dimensions:
//   - never Unlimited + ExcludeAll simultaneously;
//   - never Unlimited with a non-empty LimitedTo;
//   - never Limited with an empty LimitedTo.
func assertNoContradictions(t *testing.T, label string, app Applicability) {
	t.Helper()
	if app.Place.Value == TriUnlimited && app.Place.ExcludeAll {
		t.Errorf("%s: contradictory Place state: Value=unlimited AND ExcludeAll=true", label)
	}
	if app.Place.Value == TriUnlimited && len(app.Place.LimitedTo) > 0 {
		t.Errorf("%s: Place Value=unlimited has non-empty LimitedTo=%+v", label, app.Place.LimitedTo)
	}
	if app.Place.Value == TriLimited && len(app.Place.LimitedTo) == 0 {
		t.Errorf("%s: Place Value=limited has empty LimitedTo", label)
	}
	if app.Actor.Value == TriUnlimited && app.Actor.ExcludeAll {
		t.Errorf("%s: contradictory Actor state: Value=unlimited AND ExcludeAll=true", label)
	}
	if app.Actor.Value == TriUnlimited && len(app.Actor.LimitedTo) > 0 {
		t.Errorf("%s: Actor Value=unlimited has non-empty LimitedTo=%+v", label, app.Actor.LimitedTo)
	}
	if app.Actor.Value == TriLimited && len(app.Actor.LimitedTo) == 0 {
		t.Errorf("%s: Actor Value=limited has empty LimitedTo", label)
	}
}

// TestPlaceCorrectionCombinationMatrix tests every ordered pair of
// (Local / Global) x (Widen / Narrow) x (First / Second) on the Place
// dimension, plus non-direct global widens, base-unlimited + global-narrow,
// and hierarchical ancestor/descendant overrides.
func TestPlaceCorrectionCombinationMatrix(t *testing.T) {
	now := "2026-12-06"
	beta := Place{System: SystemPersona, Project: "project-beta"}
	gamma := Place{System: SystemPersona, Project: "project-gamma"}
	sessBeta := SessionFacts{Place: beta, Actor: ActorMain, Now: now}
	sessGamma := SessionFacts{Place: gamma, Actor: ActorMain, Now: now}

	locWiden := func(id string, p Place) ApplicabilityCorrection {
		cp := p
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityHereToo, Dimension: CorrectionDimensionPlace, Place: &cp}
	}
	locNarrow := func(id string, p Place) ApplicabilityCorrection {
		cp := p
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityNotHere, Dimension: CorrectionDimensionPlace, Place: &cp}
	}
	globWidenDirect := func(id string) ApplicabilityCorrection {
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityHereToo, Dimension: CorrectionDimensionPlace, All: true, DirectUser: true}
	}
	globWidenLow := func(id string) ApplicabilityCorrection {
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityHereToo, Dimension: CorrectionDimensionPlace, All: true, DirectUser: false}
	}
	globNarrow := func(id string) ApplicabilityCorrection {
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityNotHere, Dimension: CorrectionDimensionPlace, All: true}
	}

	cases := []struct {
		name           string
		base           ApplicabilityInput
		events         []ApplicabilityCorrection
		wantValue      TriState
		wantExcludeAll bool
		wantBetaShown  bool
		wantGammaShown bool
	}{
		// 1-4: LocalWiden first
		{
			name: "local-widen(B)->local-widen(B)",
			events: []ApplicabilityCorrection{
				locWiden("e1", beta), locWiden("e2", beta),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: true,
		},
		{
			name: "local-widen(B)->local-widen(C)",
			events: []ApplicabilityCorrection{
				locWiden("e1", beta), locWiden("e2", gamma),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: true,
		},
		{
			name: "local-widen(B)->local-narrow(B)",
			events: []ApplicabilityCorrection{
				locWiden("e1", beta), locNarrow("e2", beta),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: false, wantGammaShown: true,
		},
		{
			name: "local-widen(B)->local-narrow(C)",
			events: []ApplicabilityCorrection{
				locWiden("e1", beta), locNarrow("e2", gamma),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: false,
		},
		{
			name: "local-widen(B)->global-widen-direct",
			events: []ApplicabilityCorrection{
				locWiden("e1", beta), globWidenDirect("e2"),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: true,
		},
		{
			name: "local-widen(B)->global-narrow",
			events: []ApplicabilityCorrection{
				locWiden("e1", beta), globNarrow("e2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantBetaShown: false, wantGammaShown: false,
		},

		// 5-10: LocalNarrow first
		{
			name: "local-narrow(B)->local-widen(B)",
			events: []ApplicabilityCorrection{
				locNarrow("e1", beta), locWiden("e2", beta),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: true,
		},
		{
			name: "local-narrow(B)->local-widen(C)",
			events: []ApplicabilityCorrection{
				locNarrow("e1", beta), locWiden("e2", gamma),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: false, wantGammaShown: true,
		},
		{
			name: "local-narrow(B)->local-narrow(B)",
			events: []ApplicabilityCorrection{
				locNarrow("e1", beta), locNarrow("e2", beta),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: false, wantGammaShown: true,
		},
		{
			name: "local-narrow(B)->local-narrow(C)",
			events: []ApplicabilityCorrection{
				locNarrow("e1", beta), locNarrow("e2", gamma),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: false, wantGammaShown: false,
		},
		{
			name: "local-narrow(B)->global-widen-direct",
			events: []ApplicabilityCorrection{
				locNarrow("e1", beta), globWidenDirect("e2"),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: true,
		},
		{
			name: "local-narrow(B)->global-widen-non-direct",
			events: []ApplicabilityCorrection{
				locNarrow("e1", beta), globWidenLow("e2"),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantBetaShown: false, wantGammaShown: true,
		},
		{
			name: "local-narrow(B)->global-narrow",
			events: []ApplicabilityCorrection{
				locNarrow("e1", beta), globNarrow("e2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantBetaShown: false, wantGammaShown: false,
		},

		// 11-14: GlobalWidenDirect first
		{
			name: "global-widen-direct->local-widen(B)",
			events: []ApplicabilityCorrection{
				globWidenDirect("e1"), locWiden("e2", beta),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: true,
		},
		{
			name: "global-widen-direct->local-narrow(B)",
			events: []ApplicabilityCorrection{
				globWidenDirect("e1"), locNarrow("e2", beta),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantBetaShown: false, wantGammaShown: true,
		},
		{
			name: "global-widen-direct->global-widen-direct",
			events: []ApplicabilityCorrection{
				globWidenDirect("e1"), globWidenDirect("e2"),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: true,
		},
		{
			name: "global-widen-direct->global-narrow",
			events: []ApplicabilityCorrection{
				globWidenDirect("e1"), globNarrow("e2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantBetaShown: false, wantGammaShown: false,
		},

		// 15-19: GlobalNarrow first
		{
			name: "global-narrow->local-widen(B)",
			events: []ApplicabilityCorrection{
				globNarrow("e1"), locWiden("e2", beta),
			},
			wantValue: TriLimited, wantExcludeAll: true, wantBetaShown: true, wantGammaShown: false,
		},
		{
			name: "global-narrow->local-narrow(B)",
			events: []ApplicabilityCorrection{
				globNarrow("e1"), locNarrow("e2", beta),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantBetaShown: false, wantGammaShown: false,
		},
		{
			name: "global-narrow->global-widen-direct",
			events: []ApplicabilityCorrection{
				globNarrow("e1"), globWidenDirect("e2"),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantBetaShown: true, wantGammaShown: true,
		},
		{
			name: "global-narrow->global-widen-non-direct",
			events: []ApplicabilityCorrection{
				globNarrow("e1"), globWidenLow("e2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantBetaShown: false, wantGammaShown: false,
		},
		{
			name: "global-narrow->global-narrow",
			events: []ApplicabilityCorrection{
				globNarrow("e1"), globNarrow("e2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantBetaShown: false, wantGammaShown: false,
		},

		// Base unlimited / base limited + global narrow (no contradiction!)
		{
			name: "base-explicit-global+global-narrow",
			base: ApplicabilityInput{Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}},
			events: []ApplicabilityCorrection{
				globNarrow("e1"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantBetaShown: false, wantGammaShown: false,
		},
		{
			name: "base-person-fact+global-narrow",
			base: ApplicabilityInput{PersonFact: true},
			events: []ApplicabilityCorrection{
				globNarrow("e1"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantBetaShown: false, wantGammaShown: false,
		},
		{
			name: "base-limited(alpha)+global-narrow->local-widen(B)",
			base: ApplicabilityInput{
				Scopes:        []entry.Scope{{Kind: entry.ScopeProject, Name: "project-alpha"}},
				KnownProjects: []string{"project-alpha"},
				Evidence:      []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a", Day: now, Workspace: "project-alpha"}},
			},
			events: []ApplicabilityCorrection{
				globNarrow("e1"), locWiden("e2", beta),
			},
			wantValue: TriLimited, wantExcludeAll: true, wantBetaShown: true, wantGammaShown: false,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			in := tc.base
			in.Corrections = tc.events
			app := ComputeApplicability(in)
			assertNoContradictions(t, tc.name, app)
			if app.Place.Value != tc.wantValue {
				t.Errorf("Place.Value = %q, want %q", app.Place.Value, tc.wantValue)
			}
			if app.Place.ExcludeAll != tc.wantExcludeAll {
				t.Errorf("Place.ExcludeAll = %v, want %v", app.Place.ExcludeAll, tc.wantExcludeAll)
			}
			gotB := Match(app, sessBeta)
			if gotB.Shown != tc.wantBetaShown {
				t.Errorf("Match(beta) shown=%v reason=%q, want %v", gotB.Shown, gotB.Reason, tc.wantBetaShown)
			}
			gotG := Match(app, sessGamma)
			if gotG.Shown != tc.wantGammaShown {
				t.Errorf("Match(gamma) shown=%v reason=%q, want %v", gotG.Shown, gotG.Reason, tc.wantGammaShown)
			}
		})
	}

	// Hierarchical place overrides:
	// 1) Widen child then narrow parent -> parent hides child.
	work := Place{System: SystemPersona, Space: "work"}
	workBeta := Place{System: SystemPersona, Space: "work", Project: "project-beta"}
	workAlpha := Place{System: SystemPersona, Space: "work", Project: "project-alpha"}
	workBetaTask := Place{System: SystemPersona, Space: "work", Project: "project-beta", Task: "chats/t1"}

	widenChildThenNarrowParent := ComputeApplicability(ApplicabilityInput{
		Corrections: []ApplicabilityCorrection{
			locWiden("h1", workBeta),
			locNarrow("n1", work),
		},
	})
	assertNoContradictions(t, "widenChildThenNarrowParent", widenChildThenNarrowParent)
	if len(widenChildThenNarrowParent.Place.WidenedTo) != 0 {
		t.Errorf("parent narrow must clear prior child widen; got WidenedTo=%+v", widenChildThenNarrowParent.Place.WidenedTo)
	}
	if got := Match(widenChildThenNarrowParent, SessionFacts{Place: workBeta, Now: now}); got.Shown || got.Reason != HidePlaceCorrected {
		t.Errorf("work/beta after parent narrow: shown=%v reason=%q, want place_corrected", got.Shown, got.Reason)
	}

	// 2) Narrow parent then widen child -> child is lifted while sibling stays hidden;
	//    then narrow grandchild -> grandchild is excluded again.
	nested := ComputeApplicability(ApplicabilityInput{
		Corrections: []ApplicabilityCorrection{
			locNarrow("n1", work),
			locWiden("h1", workBeta),
			locNarrow("n2", workBetaTask),
		},
	})
	assertNoContradictions(t, "nested", nested)
	if got := Match(nested, SessionFacts{Place: workAlpha, Now: now}); got.Shown || got.Reason != HidePlaceCorrected {
		t.Errorf("work/alpha must remain excluded: shown=%v reason=%q", got.Shown, got.Reason)
	}
	if got := Match(nested, SessionFacts{Place: workBeta, Now: now}); !got.Shown {
		t.Errorf("work/beta must be lifted by h1: reason=%q detail=%q", got.Reason, got.Detail)
	}
	if got := Match(nested, SessionFacts{Place: workBetaTask, Now: now}); got.Shown || got.Reason != HidePlaceCorrected {
		t.Errorf("work/beta/t1 must be excluded by n2: shown=%v reason=%q", got.Shown, got.Reason)
	}

	// 3) Narrow child then widen parent -> parent widen clears prior child exclusion.
	narrowChildThenWidenParent := ComputeApplicability(ApplicabilityInput{
		Corrections: []ApplicabilityCorrection{
			locNarrow("n1", workBeta),
			locWiden("h1", work),
		},
	})
	assertNoContradictions(t, "narrowChildThenWidenParent", narrowChildThenWidenParent)
	if len(narrowChildThenWidenParent.Place.NotApplicableAt) != 0 {
		t.Errorf("parent widen must clear prior child exclusion; got %+v", narrowChildThenWidenParent.Place.NotApplicableAt)
	}
	if got := Match(narrowChildThenWidenParent, SessionFacts{Place: workBeta, Now: now}); !got.Shown {
		t.Errorf("work/beta after parent widen: reason=%q", got.Reason)
	}
}

// TestActorCorrectionCombinationMatrix tests every ordered pair of
// (Local / Global) x (Widen / Narrow) x (First / Second) on the Actor
// dimension, plus case-insensitive Dimension/Type and non-direct global widens.
func TestActorCorrectionCombinationMatrix(t *testing.T) {
	now := "2026-12-06"
	p := Place{System: SystemPersona}
	sessLeader := SessionFacts{Place: p, Actor: ActorLeader, Now: now}
	sessWorker := SessionFacts{Place: p, Actor: ActorWorker, Now: now}

	locWiden := func(id string, role ActorRole) ApplicabilityCorrection {
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityHereToo, Dimension: CorrectionDimensionActor, Actor: role}
	}
	locNarrow := func(id string, role ActorRole) ApplicabilityCorrection {
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityNotHere, Dimension: CorrectionDimensionActor, Actor: role}
	}
	globWidenDirect := func(id string) ApplicabilityCorrection {
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityHereToo, Dimension: CorrectionDimensionActor, All: true, DirectUser: true}
	}
	globWidenLow := func(id string) ApplicabilityCorrection {
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityHereToo, Dimension: CorrectionDimensionActor, All: true, DirectUser: false}
	}
	globNarrow := func(id string) ApplicabilityCorrection {
		return ApplicabilityCorrection{ID: id, At: now, Type: ApplicabilityNotHere, Dimension: CorrectionDimensionActor, All: true}
	}

	cases := []struct {
		name            string
		base            ApplicabilityInput
		events          []ApplicabilityCorrection
		wantValue       TriState
		wantExcludeAll  bool
		wantLeaderShown bool
		wantWorkerShown bool
	}{
		// LocalWiden first
		{
			name: "local-widen(leader)->local-widen(leader)",
			events: []ApplicabilityCorrection{
				locWiden("a1", ActorLeader), locWiden("a2", ActorLeader),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: true,
		},
		{
			name: "local-widen(leader)->local-widen(worker)",
			events: []ApplicabilityCorrection{
				locWiden("a1", ActorLeader), locWiden("a2", ActorWorker),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: true,
		},
		{
			name: "local-widen(leader)->local-narrow(leader)",
			events: []ApplicabilityCorrection{
				locWiden("a1", ActorLeader), locNarrow("a2", ActorLeader),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: false, wantWorkerShown: true,
		},
		{
			name: "local-widen(leader)->local-narrow(worker)",
			events: []ApplicabilityCorrection{
				locWiden("a1", ActorLeader), locNarrow("a2", ActorWorker),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: false,
		},
		{
			name: "local-widen(leader)->global-widen-direct",
			events: []ApplicabilityCorrection{
				locWiden("a1", ActorLeader), globWidenDirect("a2"),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: true,
		},
		{
			name: "local-widen(leader)->global-narrow",
			events: []ApplicabilityCorrection{
				locWiden("a1", ActorLeader), globNarrow("a2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantLeaderShown: false, wantWorkerShown: false,
		},

		// LocalNarrow first
		{
			name: "local-narrow(leader)->local-widen(leader)",
			events: []ApplicabilityCorrection{
				locNarrow("a1", ActorLeader), locWiden("a2", ActorLeader),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: true,
		},
		{
			name: "local-narrow(leader)->local-widen(worker)",
			events: []ApplicabilityCorrection{
				locNarrow("a1", ActorLeader), locWiden("a2", ActorWorker),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: false, wantWorkerShown: true,
		},
		{
			name: "local-narrow(leader)->local-narrow(leader)",
			events: []ApplicabilityCorrection{
				locNarrow("a1", ActorLeader), locNarrow("a2", ActorLeader),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: false, wantWorkerShown: true,
		},
		{
			name: "local-narrow(leader)->local-narrow(worker)",
			events: []ApplicabilityCorrection{
				locNarrow("a1", ActorLeader), locNarrow("a2", ActorWorker),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: false, wantWorkerShown: false,
		},
		{
			name: "local-narrow(leader)->global-widen-direct",
			events: []ApplicabilityCorrection{
				locNarrow("a1", ActorLeader), globWidenDirect("a2"),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: true,
		},
		{
			name: "local-narrow(leader)->global-widen-non-direct",
			events: []ApplicabilityCorrection{
				locNarrow("a1", ActorLeader), globWidenLow("a2"),
			},
			wantValue: TriUnstated, wantExcludeAll: false, wantLeaderShown: false, wantWorkerShown: true,
		},
		{
			name: "local-narrow(leader)->global-narrow",
			events: []ApplicabilityCorrection{
				locNarrow("a1", ActorLeader), globNarrow("a2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantLeaderShown: false, wantWorkerShown: false,
		},

		// GlobalWidenDirect first
		{
			name: "global-widen-direct->local-widen(leader)",
			events: []ApplicabilityCorrection{
				globWidenDirect("a1"), locWiden("a2", ActorLeader),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: true,
		},
		{
			name: "global-widen-direct->local-narrow(leader)",
			events: []ApplicabilityCorrection{
				globWidenDirect("a1"), locNarrow("a2", ActorLeader),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantLeaderShown: false, wantWorkerShown: true,
		},
		{
			name: "global-widen-direct->global-widen-direct",
			events: []ApplicabilityCorrection{
				globWidenDirect("a1"), globWidenDirect("a2"),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: true,
		},
		{
			name: "global-widen-direct->global-narrow",
			events: []ApplicabilityCorrection{
				globWidenDirect("a1"), globNarrow("a2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantLeaderShown: false, wantWorkerShown: false,
		},

		// GlobalNarrow first
		{
			name: "global-narrow->local-widen(leader)",
			events: []ApplicabilityCorrection{
				globNarrow("a1"), locWiden("a2", ActorLeader),
			},
			wantValue: TriLimited, wantExcludeAll: true, wantLeaderShown: true, wantWorkerShown: false,
		},
		{
			name: "global-narrow->local-narrow(leader)",
			events: []ApplicabilityCorrection{
				globNarrow("a1"), locNarrow("a2", ActorLeader),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantLeaderShown: false, wantWorkerShown: false,
		},
		{
			name: "global-narrow->global-widen-direct",
			events: []ApplicabilityCorrection{
				globNarrow("a1"), globWidenDirect("a2"),
			},
			wantValue: TriUnlimited, wantExcludeAll: false, wantLeaderShown: true, wantWorkerShown: true,
		},
		{
			name: "global-narrow->global-widen-non-direct",
			events: []ApplicabilityCorrection{
				globNarrow("a1"), globWidenLow("a2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantLeaderShown: false, wantWorkerShown: false,
		},
		{
			name: "global-narrow->global-narrow",
			events: []ApplicabilityCorrection{
				globNarrow("a1"), globNarrow("a2"),
			},
			wantValue: TriUnstated, wantExcludeAll: true, wantLeaderShown: false, wantWorkerShown: false,
		},

		// Base limited + global narrow -> local widen
		{
			name: "base-limited(worker)+global-narrow->local-widen(leader)",
			base: ApplicabilityInput{AddressedActors: []ActorRole{ActorWorker}},
			events: []ApplicabilityCorrection{
				globNarrow("a1"), locWiden("a2", ActorLeader),
			},
			wantValue: TriLimited, wantExcludeAll: true, wantLeaderShown: true, wantWorkerShown: false,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			in := tc.base
			in.Corrections = tc.events
			app := ComputeApplicability(in)
			assertNoContradictions(t, tc.name, app)
			if app.Actor.Value != tc.wantValue {
				t.Errorf("Actor.Value = %q, want %q", app.Actor.Value, tc.wantValue)
			}
			if app.Actor.ExcludeAll != tc.wantExcludeAll {
				t.Errorf("Actor.ExcludeAll = %v, want %v", app.Actor.ExcludeAll, tc.wantExcludeAll)
			}
			gotL := Match(app, sessLeader)
			if gotL.Shown != tc.wantLeaderShown {
				t.Errorf("Match(leader) shown=%v reason=%q, want %v", gotL.Shown, gotL.Reason, tc.wantLeaderShown)
			}
			gotW := Match(app, sessWorker)
			if gotW.Shown != tc.wantWorkerShown {
				t.Errorf("Match(worker) shown=%v reason=%q, want %v", gotW.Shown, gotW.Reason, tc.wantWorkerShown)
			}
		})
	}

	// Non-direct global actor widen must record basis on Actor.Basis and NOT on Place.Basis.
	lowActor := ComputeApplicability(ApplicabilityInput{
		Corrections: []ApplicabilityCorrection{globWidenLow("low1")},
	})
	if !containsString(lowActor.Actor.Basis, "actor_global_here_too_not_direct") {
		t.Errorf("Actor.Basis=%v missing actor_global_here_too_not_direct", lowActor.Actor.Basis)
	}
	if containsString(lowActor.Place.Basis, "actor_global_here_too_not_direct") {
		t.Errorf("Place.Basis=%v polluted by actor basis", lowActor.Place.Basis)
	}

	// Case-insensitive Dimension & Type normalization.
	cased := ComputeApplicability(ApplicabilityInput{
		Corrections: []ApplicabilityCorrection{
			{ID: "c1", Type: "NOT_APPLICABLE_HERE", Dimension: " ACTOR ", All: true},
			{ID: "c2", Type: "Applies_Here_Too", Dimension: "Actor", Actor: " Leader "},
		},
	})
	assertNoContradictions(t, "cased-actor", cased)
	if !cased.Actor.ExcludeAll || cased.Place.ExcludeAll {
		t.Fatalf("cased dimension routed wrong: actor.ExcludeAll=%v place.ExcludeAll=%v", cased.Actor.ExcludeAll, cased.Place.ExcludeAll)
	}
	if got := Match(cased, sessLeader); !got.Shown {
		t.Errorf("cased actor leader should be lifted: %s", got.Reason)
	}
	if got := Match(cased, sessWorker); got.Shown || got.Reason != HideActorCorrected {
		t.Errorf("cased actor worker should stay excluded: shown=%v reason=%q", got.Shown, got.Reason)
	}

	// Revocation chain edge cases: triple revoke, self-revoke, revoke after global narrow.
	triple := ComputeApplicability(ApplicabilityInput{
		Corrections: []ApplicabilityCorrection{
			locNarrow("n1", ActorLeader),
			{ID: "r1", Type: ApplicabilityRevoke, Revokes: "n1"},
			{ID: "r2", Type: ApplicabilityRevoke, Revokes: "r1"},
			{ID: "r3", Type: ApplicabilityRevoke, Revokes: "r2"},
		},
	})
	if len(triple.Actor.Excluded) != 0 {
		t.Errorf("triple revoke must cancel n1; excluded=%+v", triple.Actor.Excluded)
	}

	selfRevoke := ComputeApplicability(ApplicabilityInput{
		Corrections: []ApplicabilityCorrection{
			locNarrow("n1", ActorLeader),
			{ID: "r1", Type: ApplicabilityRevoke, Revokes: "r1"},
		},
	})
	if !roleIn(ActorLeader, selfRevoke.Actor.Excluded) {
		t.Errorf("self-revoke must have no effect on n1; excluded=%+v", selfRevoke.Actor.Excluded)
	}

	revokeGlobalNarrow := ComputeApplicability(ApplicabilityInput{
		Corrections: []ApplicabilityCorrection{
			globWidenDirect("g1"),
			globNarrow("n1"),
			{ID: "r1", Type: ApplicabilityRevoke, Revokes: "n1"},
		},
	})
	assertNoContradictions(t, "revokeGlobalNarrow", revokeGlobalNarrow)
	if revokeGlobalNarrow.Actor.Value != TriUnlimited || revokeGlobalNarrow.Actor.ExcludeAll {
		t.Errorf("revoking global narrow must restore prior global widen: value=%q excludeAll=%v",
			revokeGlobalNarrow.Actor.Value, revokeGlobalNarrow.Actor.ExcludeAll)
	}
}

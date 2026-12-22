package entry

import "testing"

func TestMergeLeverageKeepExisting(t *testing.T) {
	t.Run("does_not_widen_or_lengthen", func(t *testing.T) {
		e := &Entry{Leverage: &Leverage{
			Reach:             ReachProject,
			Horizon:           HorizonWeeks,
			Principle:         "keep reversible steps",
			PrincipleInferred: true,
		}}
		e.MergeLeverageKeepExisting(&Leverage{
			Reach:     ReachCrossProject,
			Horizon:   HorizonLasting,
			Principle: "always keep rollback steps",
			Dimension: "decision",
			Hint:      "before config change",
		})
		if e.Leverage.Reach != ReachProject {
			t.Fatalf("Reach widened: got %q, want %q", e.Leverage.Reach, ReachProject)
		}
		if e.Leverage.Horizon != HorizonWeeks {
			t.Fatalf("Horizon lengthened: got %q, want %q", e.Leverage.Horizon, HorizonWeeks)
		}
		if e.Leverage.Principle != "always keep rollback steps" || e.Leverage.PrincipleInferred {
			t.Fatalf("stated principle should replace inferred: got %+v", e.Leverage)
		}
		if e.Leverage.Dimension != "decision" || e.Leverage.Hint != "before config change" {
			t.Fatalf("empty dimension/hint should fill: got %+v", e.Leverage)
		}
	})

	t.Run("does_not_narrow_or_shorten", func(t *testing.T) {
		e := &Entry{Leverage: &Leverage{
			Reach:   ReachCrossProject,
			Horizon: HorizonLasting,
		}}
		e.MergeLeverageKeepExisting(&Leverage{
			Reach:   ReachOneOff,
			Horizon: HorizonDays,
		})
		if e.Leverage.Reach != ReachCrossProject {
			t.Fatalf("Reach narrowed: got %q, want %q", e.Leverage.Reach, ReachCrossProject)
		}
		if e.Leverage.Horizon != HorizonLasting {
			t.Fatalf("Horizon shortened: got %q, want %q", e.Leverage.Horizon, HorizonLasting)
		}
	})

	t.Run("fills_empty_fields_only", func(t *testing.T) {
		e := &Entry{Leverage: &Leverage{Reach: ReachProject}}
		e.MergeLeverageKeepExisting(&Leverage{Reach: ReachEveryTurn, Horizon: HorizonMonths})
		if e.Leverage.Reach != ReachProject || e.Leverage.Horizon != HorizonMonths {
			t.Fatalf("unexpected fill: got %+v", e.Leverage)
		}
	})

	t.Run("nil_existing_adopts_incoming", func(t *testing.T) {
		e := &Entry{}
		e.MergeLeverageKeepExisting(&Leverage{Reach: ReachTaskKind, Horizon: HorizonWeeks})
		if e.Leverage == nil || e.Leverage.Reach != ReachTaskKind || e.Leverage.Horizon != HorizonWeeks {
			t.Fatalf("unexpected leverage: %+v", e.Leverage)
		}
	})
}

func TestMergeReachAndHorizonScoped(t *testing.T) {
	if !IsBindingReach(ReachProject) || !IsBindingReach(ReachOneOff) {
		t.Fatal("project and one_off must be binding reaches")
	}
	for _, r := range []string{"", ReachTaskKind, ReachCrossProject, ReachEveryTurn} {
		if IsBindingReach(r) {
			t.Fatalf("reach %q must not be binding", r)
		}
	}

	// Binding reaches must match identically.
	if got, ok := MergeReachScoped(ReachProject, ReachProject); !ok || got != ReachProject {
		t.Fatalf("project+project = (%q, %v)", got, ok)
	}
	if got, ok := MergeReachScoped(ReachOneOff, ReachOneOff); !ok || got != ReachOneOff {
		t.Fatalf("one_off+one_off = (%q, %v)", got, ok)
	}
	for _, pair := range [][2]string{
		{ReachProject, ReachOneOff},
		{ReachProject, ""},
		{ReachProject, ReachCrossProject},
		{ReachOneOff, ReachTaskKind},
		{ReachEveryTurn, ReachProject},
	} {
		if got, ok := MergeReachScoped(pair[0], pair[1]); ok {
			t.Fatalf("MergeReachScoped(%q, %q) = (%q, true), want incompatible", pair[0], pair[1], got)
		}
		if got, ok := MergeReachScoped(pair[1], pair[0]); ok {
			t.Fatalf("MergeReachScoped(%q, %q) = (%q, true), want incompatible", pair[1], pair[0], got)
		}
	}

	// Non-binding reaches are symmetric and pick fixed preference [task_kind, cross_project, every_turn].
	for _, tc := range []struct {
		a, b, want string
	}{
		{"", "", ""},
		{"", ReachEveryTurn, ReachEveryTurn},
		{ReachCrossProject, ReachEveryTurn, ReachCrossProject},
		{ReachTaskKind, ReachEveryTurn, ReachTaskKind},
		{ReachTaskKind, ReachCrossProject, ReachTaskKind},
	} {
		ab, ok1 := MergeReachScoped(tc.a, tc.b)
		ba, ok2 := MergeReachScoped(tc.b, tc.a)
		if !ok1 || !ok2 || ab != tc.want || ba != tc.want {
			t.Fatalf("non-binding (%q,%q) = (%q,%v)/(%q,%v), want %q", tc.a, tc.b, ab, ok1, ba, ok2, tc.want)
		}
	}

	// Horizon takes shorter non-empty value symmetrically.
	for _, tc := range []struct {
		a, b, want string
	}{
		{"", "", ""},
		{"", HorizonMonths, HorizonMonths},
		{HorizonDays, HorizonLasting, HorizonDays},
		{HorizonWeeks, HorizonMonths, HorizonWeeks},
		{HorizonMonths, HorizonLasting, HorizonMonths},
	} {
		if ab, ba := MergeHorizonScoped(tc.a, tc.b), MergeHorizonScoped(tc.b, tc.a); ab != tc.want || ba != tc.want {
			t.Fatalf("horizon (%q,%q) = %q/%q, want %q", tc.a, tc.b, ab, ba, tc.want)
		}
	}

	// Precondition safety: conflicting binding reach leaves existing Reach untouched rather than widening.
	e := &Entry{Leverage: &Leverage{Reach: ReachProject, Horizon: HorizonMonths}}
	e.MergeLeverageScoped(&Leverage{Reach: ReachEveryTurn, Horizon: HorizonWeeks})
	if e.Leverage.Reach != ReachProject || e.Leverage.Horizon != HorizonWeeks {
		t.Fatalf("conflicting binding reach mutated Reach: %+v", e.Leverage)
	}
}

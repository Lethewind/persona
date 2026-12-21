package reworkescalation

import "testing"

// The authoritative quality count must (a) count only explicitly quality-attributed
// substantive_new reviews, (b) de-duplicate rows sharing a failure identity, and
// (c) keep external input and unmarked scope changes out of the quality bucket.
func TestCountQualityFailuresDedupAndClassification(t *testing.T) {
	reviews := []QualityReview{
		NewQualityReview("rework", "substantive_new", true, "f-alpha", "alpha", "", 1),
		// A duplicated review row for the same defect (replay/ledger double write).
		NewQualityReview("rework", "substantive_new", true, "f-alpha", "alpha", "", 2),
		// Gamma is a new requirement: isolated, not quality.
		NewQualityReview("rework", "external_input", false, "req-gamma", "", "", 3),
		// An unmarked substantive_new keeps legacy ladder semantics but is not a
		// proven quality defect for the contract count.
		NewQualityReview("rework", "substantive_new", false, "", "", "", 4),
		// Beta is a distinct quality defect.
		NewQualityReview("rework", "substantive_new", true, "f-beta", "beta", "", 5),
	}
	n, ids, complete := CountQualityFailures(reviews)
	if n != 2 || !complete {
		t.Fatalf("count=%d ids=%v complete=%v, want 2 distinct complete", n, ids, complete)
	}
	if len(ids) != 2 {
		t.Fatalf("ids=%v, want two stable ids", ids)
	}
}

// Missing explicit ids are derived from criterion/fingerprint; identical evidence
// maps to the same id (de-dup across signals), different criteria stay distinct.
func TestDeriveFailureIDStableAndDistinct(t *testing.T) {
	a := DeriveFailureID("alpha", "beta=yellow")
	a2 := DeriveFailureID("alpha", "beta=yellow")
	b := DeriveFailureID("beta", "beta=yellow")
	if a == "" || a != a2 {
		t.Fatalf("derived id unstable/empty: %q %q", a, a2)
	}
	if a == b {
		t.Fatal("different defects derived the same failure id")
	}
	if DeriveFailureID("", "  ") != "" {
		t.Fatal("empty evidence must not derive an id")
	}
}

// A quality row with no criterion/fingerprint is counted for the legacy ladder but
// flagged incomplete so a handoff proposal cannot be built on a guessable id.
func TestCountQualityFailuresIncompleteIdentity(t *testing.T) {
	reviews := []QualityReview{
		NewQualityReview("rework", "substantive_new", true, "", "", "", 1),
		NewQualityReview("rework", "substantive_new", true, "", "", "", 2),
	}
	n, _, complete := CountQualityFailures(reviews)
	if n != 2 {
		t.Fatalf("legacy rounds should still count, got %d", n)
	}
	if complete {
		t.Fatal("identity without criterion/fingerprint must be incomplete")
	}
}

// The confirmation rule maps the durable supervision evidence to stall_confirmed.
func TestStallEvidenceConfirmation(t *testing.T) {
	cases := []struct {
		name string
		e    StallEvidence
		want bool
		code string
	}{
		{"two healthy same-stretch windows", NewStallEvidence(2, true, false, false, true), true, "confirmed"},
		{"single window", NewStallEvidence(1, true, false, false, true), false, "single_window_unconfirmed"},
		{"observation fault is unknown", NewStallEvidence(3, false, false, false, true), false, "observation_fault_unknown"},
		{"active wait freezes", NewStallEvidence(3, true, true, false, true), false, "active_wait_frozen"},
		{"real progress clears", NewStallEvidence(3, true, false, true, true), false, "real_progress_cleared"},
		{"new stretch resets", NewStallEvidence(5, true, false, false, false), false, "stretch_changed_reset"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.e.Confirmed(); got != tc.want {
				t.Fatalf("Confirmed=%v want %v", got, tc.want)
			}
			if reason := tc.e.ConfirmationReason(); reason != tc.code {
				t.Fatalf("reason=%q want %q", reason, tc.code)
			}
		})
	}
}

// The Hub adapter can assemble the full authoritative observation from cycle
// reviews plus stall evidence in one call; quality precedence wins when a stall is
// reclassified into a quality defect.
func TestAdapterBuildsObservationWithQualityPrecedence(t *testing.T) {
	reviews := []QualityReview{
		NewQualityReview("rework", "substantive_new", true, "f-alpha", "alpha", "", 1),
		NewQualityReview("rework", "substantive_new", true, "f-beta", "beta", "", 2),
	}
	n, ids, complete := CountQualityFailures(reviews)
	stall := NewStallEvidence(3, true, false, false, true)
	obs := NewObservation().WithTodo("t").WithTrigger("trig-2").WithFailure(ids[1]).
		WithSignal(SignalQuality).WithQualityFailures(n)
	e := Evaluate(nil, obs)
	if e.Action() != ActionHandoff || !complete || len(ids) != 2 {
		t.Fatalf("adapter eval=%s complete=%v ids=%v", e.Action(), complete, ids)
	}
	// The same event viewed as stall-only during the trial never escalates.
	stallObs := NewObservation().WithTrigger("trig-2").WithFailure("f-beta").
		WithSignal(SignalStalled).WithStallConfirmed(stall.Confirmed())
	se := Evaluate(nil, stallObs)
	if se.Action() != ActionKeep || se.Reason() != ReasonStallObservationTrial {
		t.Fatalf("stall eval=%s/%s", se.Action(), se.Reason())
	}
}

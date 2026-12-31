package okr

import (
	"reflect"
	"testing"
	"time"
)

func floatPtr(v float64) *float64 { return &v }

func TestReconcileResetsPendingGapAfterUntrustedObservation(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	spec := MetricSpec{
		ID:                "latency",
		DirectionID:       "dir",
		Title:             "P95",
		Direction:         LowerIsBetter,
		Baseline:          floatPtr(100),
		DefinitionVersion: "v1",
	}
	series := MetricSeries{
		ID:              "primary",
		MetricID:        "latency",
		EnvFingerprint:  "env",
		Role:            SeriesPrimary,
		ExpectedCadence: 24 * time.Hour,
	}
	observations := []Observation{
		{ID: "obs-1", SeriesID: "primary", Value: 100, MeasuredAt: base, EnvFingerprint: "env", Quality: QualityVerified},
		{ID: "obs-2", SeriesID: "primary", Value: 101, MeasuredAt: base.Add(time.Hour), EnvFingerprint: "env", Quality: QualitySuspect},
		{ID: "obs-3", SeriesID: "primary", Value: 99, MeasuredAt: base.Add(2 * time.Hour), EnvFingerprint: "env", Quality: QualityVerified},
		{ID: "obs-4", SeriesID: "primary", Value: 98, MeasuredAt: base.Add(3 * time.Hour), EnvFingerprint: "env", Quality: QualityVerified},
		{ID: "obs-5", SeriesID: "primary", Value: 97, MeasuredAt: base.Add(4 * time.Hour), EnvFingerprint: "env", Quality: QualityVerified},
	}

	result, err := Reconcile(spec, series, observations)
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}

	var untrusted, missingSamples []Breakpoint
	for _, breakpoint := range result.Breakpoints {
		switch breakpoint.Reason {
		case BreakpointUntrustedObservation:
			untrusted = append(untrusted, breakpoint)
		case BreakpointMissingSamples:
			missingSamples = append(missingSamples, breakpoint)
		}
	}

	if len(untrusted) != 2 {
		t.Fatalf("untrusted breakpoints = %d (%+v), want 2", len(untrusted), untrusted)
	}
	wantUntrusted := []Breakpoint{
		{FromObsID: "obs-1", ToObsID: "obs-2", Reason: BreakpointUntrustedObservation},
		{FromObsID: "obs-1", ToObsID: "obs-3", Reason: BreakpointUntrustedObservation},
	}
	if !breakpointsEqual(untrusted, wantUntrusted) {
		t.Fatalf("untrusted breakpoints = %+v, want %+v", untrusted, wantUntrusted)
	}
	if len(missingSamples) != 1 {
		t.Fatalf("missing-sample breakpoints = %d (%+v), want 1", len(missingSamples), missingSamples)
	}
	if got := missingSamples[0]; got.FromObsID != "obs-1" || got.ToObsID != "obs-3" {
		t.Fatalf("missing-sample breakpoint = %+v, want obs-1 -> obs-3", got)
	}

	for _, breakpoint := range result.Breakpoints {
		if breakpoint.ToObsID == "obs-4" || breakpoint.ToObsID == "obs-5" {
			t.Fatalf("breakpoint after recovered measurement: %+v", breakpoint)
		}
	}
}

func breakpointsEqual(got, want []Breakpoint) bool {
	return reflect.DeepEqual(got, want)
}

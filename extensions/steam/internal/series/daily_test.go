package series

import (
	"slices"
	"testing"
	"time"
)

func TestPutDailyUsesLatestObservationInUTCOrder(t *testing.T) {
	boundary := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	local := boundary.In(time.FixedZone("west", -8*3600))
	before, after := boundary.Add(-time.Minute), boundary.Add(time.Minute)
	at := func(value time.Time) time.Time { return value }
	var observations []time.Time
	for _, sample := range []time.Time{local, before, after} {
		var changed bool
		observations, changed = PutDaily(observations, sample, at)
		if !changed {
			t.Fatalf("missed observation %v", sample)
		}
	}
	for _, sample := range []time.Time{local, after} {
		got, changed := PutDaily(observations, sample, at)
		if changed || !slices.Equal(got, []time.Time{before, after}) {
			t.Fatalf("older or identical sample changed the series: %v", got)
		}
	}
}

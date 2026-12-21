package repository

import (
	"testing"
	"time"
)

func TestPRFollowupWatchStatusHelpers(t *testing.T) {
	for _, tc := range []struct {
		name          string
		watchStatus   string
		wantEffective string
		wantUnwatched bool
	}{
		{name: "legacy empty reads active", watchStatus: "", wantEffective: PRFollowupWatchActive, wantUnwatched: false},
		{name: "explicit active", watchStatus: PRFollowupWatchActive, wantEffective: PRFollowupWatchActive, wantUnwatched: false},
		{name: "host not connected", watchStatus: PRFollowupWatchHostNotConnected, wantEffective: PRFollowupWatchHostNotConnected, wantUnwatched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := PRFollowup{WatchStatus: tc.watchStatus}
			if got := f.EffectiveWatchStatus(); got != tc.wantEffective {
				t.Fatalf("EffectiveWatchStatus() = %q, want %q", got, tc.wantEffective)
			}
			if got := f.IsUnwatched(); got != tc.wantUnwatched {
				t.Fatalf("IsUnwatched() = %v, want %v", got, tc.wantUnwatched)
			}
		})
	}
}

func TestPRFollowupRecheck(t *testing.T) {
	ten := 10 * time.Minute
	for _, tc := range []struct {
		name   string
		reason string
		every  time.Duration
		want   time.Duration
	}{
		{"watched keeps the cadence", "", ten, ten},
		{"a host that is not connected keeps the cadence", PRFollowupReasonHostNotConnected, ten, ten},
		{"a host no code host reads waits an hour", PRFollowupReasonUnsupportedHost, ten, UnreadableRecheck},
		{"a longer cadence stays", PRFollowupReasonUnsupportedHost, 2 * time.Hour, 2 * time.Hour},
		{"no cadence polls on every sweep", PRFollowupReasonUnsupportedHost, 0, 0},
	} {
		f := PRFollowup{WatchStatus: PRFollowupWatchHostNotConnected, WatchReason: tc.reason}
		if got := f.Recheck(tc.every); got != tc.want {
			t.Errorf("%s: Recheck(%v) = %v, want %v", tc.name, tc.every, got, tc.want)
		}
	}
}

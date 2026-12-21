package stallpolicy

import (
	"testing"
	"time"
)

func TestContinuousOverdueEligibility(t *testing.T) {
	now := time.Date(2026, 1, 8, 10, 0, 0, 0, time.UTC)
	due := now.Add(-72 * time.Hour)
	for _, tc := range []struct {
		name, state                    string
		cancelled, done, waiting, want bool
	}{
		{name: "open", want: true},
		{name: "rework", state: "rework", want: true},
		{name: "cancelled", cancelled: true},
		{name: "done", done: true},
		{name: "parked", state: "parked"},
		{name: "owner decision", state: "needs_user"},
		{name: "pending card", waiting: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, ok := OverdueStuck(NewOverdueInput(due, now, tc.state, tc.cancelled, tc.done, tc.waiting, false, time.Time{}, time.Hour, 0))
			if ok != tc.want || ok && c.Minutes() != int(now.Sub(due).Minutes()) {
				t.Fatalf("got %+v, eligible=%v", c, ok)
			}
		})
	}
}

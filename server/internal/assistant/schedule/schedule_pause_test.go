package schedule

import (
	"context"
	"testing"
)

type pauseGateTestHost struct {
	paused bool
}

func (h pauseGateTestHost) SchedulesPaused(context.Context) bool { return h.paused }

func TestSchedulesPaused(t *testing.T) {
	for _, tc := range []struct {
		name string
		host any
		want bool
	}{
		{name: "nil host", host: nil, want: false},
		{name: "host without gate", host: struct{}{}, want: false},
		{name: "resumed", host: pauseGateTestHost{paused: false}, want: false},
		{name: "paused", host: pauseGateTestHost{paused: true}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := schedulesPaused(context.Background(), tc.host); got != tc.want {
				t.Fatalf("schedulesPaused = %t, want %t", got, tc.want)
			}
		})
	}
}

package claudemodelpick

import (
	"testing"
	"time"
)

// choice is what the node holds for a session in a case of TestNeeded.
type choice struct {
	Stored, Fingerprint, Pending string
	PendingAt                    time.Time
}

func TestNeeded(t *testing.T) {
	at := time.Date(2026, 12, 16, 6, 10, 36, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		model string
		c     choice
		want  bool
	}{
		{"the launch model from a configuration", "picked", choice{Stored: "launch", Fingerprint: "fp"}, true},
		{"already the pick", "picked", choice{Stored: "picked"}, false},
		{"stored with a fingerprint", "picked", choice{Stored: "picked", Fingerprint: "fp"}, true},
		{"the launcher default", "", choice{Stored: "launch"}, true},
		{"already the default", "", choice{}, false},
		{"the app's own switch, confirmed", "app", choice{Stored: "launch", Pending: "app", PendingAt: at.Add(time.Second)}, true},
		{"stored, noted in memory", "app", choice{Stored: "app", Pending: "app", PendingAt: at}, false},
		{"a newer app pick waits for its record", "picked", choice{Stored: "launch", Pending: "app", PendingAt: at.Add(time.Second)}, false},
		{"an older app pick", "picked", choice{Stored: "launch", Pending: "app", PendingAt: at.Add(-time.Second)}, true},
		{"the stored pick, an older app pick in memory", "picked", choice{Stored: "picked", Pending: "app", PendingAt: at.Add(-time.Second)}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Needed(tc.model, at, tc.c.Stored, tc.c.Fingerprint, tc.c.Pending, tc.c.PendingAt); got != tc.want {
				t.Fatalf("Needed(%q, %+v) = %v, want %v", tc.model, tc.c, got, tc.want)
			}
		})
	}
}

func TestCurrent(t *testing.T) {
	started := time.Date(2026, 12, 16, 6, 6, 4, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		at, started time.Time
		want        bool
	}{
		{"after the process started", started.Add(4 * time.Minute), started, true},
		{"as it started", started, started, true},
		{"from an earlier run", started.Add(-time.Hour), started, false},
		{"start unknown", started.Add(time.Minute), time.Time{}, false},
		{"no switch", time.Time{}, started, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Current(tc.at, tc.started); got != tc.want {
				t.Fatalf("Current(%v, %v) = %v, want %v", tc.at, tc.started, got, tc.want)
			}
		})
	}
}

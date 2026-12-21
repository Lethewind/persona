package claude

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestRapidReadyStreakMachine models the consecutive quiet input-box streak:
// only two consecutive qualifying looks ready Claude; any non-quiet look resets.
func TestRapidReadyStreakMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// A random run of qualifying/non-qualifying looks.
		qualifying := rapid.SliceOfN(rapid.Bool(), 0, 12).Draw(rt, "looks")
		streak := 0
		readyAt := -1
		for i, ok := range qualifying {
			next, ready := ReadyStreakNext(streak, ok)
			if ok {
				if next != streak+1 {
					t.Fatalf("qualifying look %d: streak %d -> %d, want +1", i, streak, next)
				}
				if ready != (next >= ReadyStreakNeeded) {
					t.Fatalf("qualifying look %d: ready=%v but streak=%d", i, ready, next)
				}
				if readyAt < 0 && ready {
					readyAt = i
				}
			} else {
				if next != 0 || ready {
					t.Fatalf("non-qualifying look %d did not reset: next=%d ready=%v", i, next, ready)
				}
			}
			streak = next
		}
		// The first ready index must be exactly the second consecutive qualifying look.
		if readyAt >= 0 {
			if readyAt < 1 || !qualifying[readyAt] || !qualifying[readyAt-1] {
				t.Fatalf("ready at %d without two consecutive qualifying looks: %v", readyAt, qualifying)
			}
		}
	})
}

// TestRapidGoneSinceTimer models the shell-in-front exit timer: it disarms on
// reset conditions, arms on the first qualifying tick and fires only after the
// configured wait.
func TestRapidGoneSinceTimer(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		wait := time.Duration(rapid.Int64Range(1_000_000, 50_000_000).Draw(rt, "waitNanos"))
		now := time.Unix(1_700_000_000, 0)
		since := time.Time{}

		// A reset condition always clears the timer.
		since, fired := GoneSinceTick(now, now, false, true, wait)
		if !since.IsZero() || fired {
			t.Fatal("!sawClaude must disarm the timer")
		}
		since, fired = GoneSinceTick(now, now, true, false, wait)
		if !since.IsZero() || fired {
			t.Fatal("!shellInFront must disarm the timer")
		}

		// First qualifying tick arms at now and does not fire immediately.
		since, fired = GoneSinceTick(time.Time{}, now, true, true, wait)
		if since != now || fired {
			t.Fatal("first qualifying tick must arm without firing")
		}
		// Before the wait elapses: still not fired, same anchor.
		since, fired = GoneSinceTick(since, now.Add(wait/2), true, true, wait)
		if fired || !since.Equal(now) {
			t.Fatal("timer must not fire before the wait elapses")
		}
		// At/after the wait: fired.
		since, fired = GoneSinceTick(since, now.Add(wait), true, true, wait)
		if !fired {
			t.Fatal("timer must fire once the wait elapses")
		}
	})
}

// TestShellsInFrontClassification covers the all-shells predicate including the
// empty and mixed cases.
func TestShellsInFrontClassification(t *testing.T) {
	if ShellsInFront(nil) {
		t.Fatal("no foreground names must not count as shells in front")
	}
	if !ShellsInFront([]string{"zsh", "bash"}) {
		t.Fatal("shell names must count as all-shells")
	}
	if ShellsInFront([]string{"zsh", "claude"}) {
		t.Fatal("a non-shell foreground program must make the predicate false")
	}
}

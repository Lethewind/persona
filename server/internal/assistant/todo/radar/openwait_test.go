package radar

import (
	"strings"
	"testing"
	"time"
)

func TestOpenEndedWaitEligible(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	// Fixed ages pin the seven-day policy so a threshold mutation cannot move the fixtures.
	old := now.Add(-8 * 24 * time.Hour)
	young := now.Add(-6 * 24 * time.Hour)

	t.Run("eligible after seven days with no deadline or blocker", func(t *testing.T) {
		key, minutes, ok := OpenEndedWaitEligible(now, old, "external", "a result outside this hub", false, false)
		if !ok {
			t.Fatal("expected eligible")
		}
		if minutes < 7*24*60 {
			t.Fatalf("minutes = %d, want >= 10080", minutes)
		}
		if !strings.HasPrefix(key, OpenWaitKeyPrefix) {
			t.Fatalf("key %q must carry the open-wait namespace", key)
		}
	})

	t.Run("under seven days stays quiet", func(t *testing.T) {
		if _, _, ok := OpenEndedWaitEligible(now, young, "external", "wait", false, false); ok {
			t.Fatal("a six-day-old wait must not surface")
		}
	})

	t.Run("any deadline suppresses", func(t *testing.T) {
		if _, _, ok := OpenEndedWaitEligible(now, old, "external", "wait", true, false); ok {
			t.Fatal("an explicit deadline must suppress")
		}
	})

	t.Run("any live blocker suppresses", func(t *testing.T) {
		if _, _, ok := OpenEndedWaitEligible(now, old, "external", "wait", false, true); ok {
			t.Fatal("a live next step must suppress")
		}
	})

	t.Run("non-external kind or empty text suppresses", func(t *testing.T) {
		if _, _, ok := OpenEndedWaitEligible(now, old, "owner_decision", "wait", false, false); ok {
			t.Fatal("owner_decision has its own path")
		}
		if _, _, ok := OpenEndedWaitEligible(now, old, "external", "   ", false, false); ok {
			t.Fatal("empty waiting_on is not a credible wait")
		}
	})

	t.Run("zero or future baseline suppresses", func(t *testing.T) {
		if _, _, ok := OpenEndedWaitEligible(now, time.Time{}, "external", "wait", false, false); ok {
			t.Fatal("zero baseline must not age")
		}
		if _, _, ok := OpenEndedWaitEligible(now, now.Add(time.Hour), "external", "wait", false, false); ok {
			t.Fatal("future baseline must not age")
		}
	})
}

func TestOpenWaitKeyStableWithinWindowAndRollsWeek(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	since := now.Add(-10 * 24 * time.Hour)
	k1 := OpenWaitPhaseKey(since, now)
	k2 := OpenWaitPhaseKey(since, now.Add(2*time.Hour))
	if k1 != k2 {
		t.Fatalf("same seven-day window must share a key: %q vs %q", k1, k2)
	}
	k3 := OpenWaitPhaseKey(since, now.Add(8*24*time.Hour))
	if k1 == k3 {
		t.Fatal("a later review window must mint a new key for a recurring nudge")
	}
}

func TestOpenWaitAnchorAdvancesOnlyOnRealChanges(t *testing.T) {
	created := time.Date(2026, 12, 9, 16, 48, 0, 0, time.UTC)
	if got := OpenWaitAnchor(created, nil, nil); !got.Equal(created) {
		t.Fatalf("anchor = %v, want created", got)
	}
	reopened := created.Add(2 * 24 * time.Hour)
	if got := OpenWaitAnchor(created, &reopened, nil); !got.Equal(reopened) {
		t.Fatalf("anchor = %v, want reopen", got)
	}
	restored := created.Add(3 * 24 * time.Hour)
	if got := OpenWaitAnchor(created, nil, &restored); !got.Equal(restored) {
		t.Fatalf("anchor = %v, want restore", got)
	}
	resolved := created.Add(5 * 24 * time.Hour)
	if got := OpenWaitAnchor(created, nil, nil, resolved); !got.Equal(resolved) {
		t.Fatalf("anchor = %v, want real blocker event %v", got, resolved)
	}
}

func TestOpenWaitWeeklyKeyIgnoresOrdinaryClockJitter(t *testing.T) {
	created := time.Date(2026, 12, 9, 16, 48, 0, 0, time.UTC)
	now := created.Add(11 * 24 * time.Hour)
	k1 := OpenWaitPhaseKey(created, now)
	k2 := OpenWaitPhaseKey(created, now.Add(3*time.Hour))
	if k1 != k2 {
		t.Fatalf("jitter inside the same weekly window must keep one key: %q vs %q", k1, k2)
	}
}

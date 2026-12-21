package assistant

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestReleaseWindowKeepsOnlyValuesInRange(t *testing.T) {
	for _, c := range []struct {
		minutes, tokens int
		wantAfter       time.Duration
		wantTokens      int
	}{
		{0, 0, 0, 0},
		{4, 9999, 0, 0},
		{56, 10000001, 0, 0},
		{-1, -1, 0, 0},
		{5, 10000, 5 * time.Minute, 10000},
		{55, 10000000, 55 * time.Minute, 10000000},
		{45, 0, 45 * time.Minute, 0},
		{0, 200000, 0, 200000},
	} {
		after, tokens := ReleaseWindow(assistantwire.IdleCompaction{ReleaseMinutes: c.minutes, ReleaseTokens: c.tokens})
		if after != c.wantAfter || tokens != c.wantTokens {
			t.Fatalf("ReleaseWindow(%d, %d) = (%v, %d), want (%v, %d)",
				c.minutes, c.tokens, after, tokens, c.wantAfter, c.wantTokens)
		}
	}
}

func TestReleaseThresholdDecisions(t *testing.T) {
	if !ReleaseReapable(45*time.Minute, 46*time.Minute) || ReleaseReapable(45*time.Minute, 44*time.Minute) {
		t.Fatal("ReleaseReapable must be strictly past the window")
	}
	if ReleaseReapable(0, time.Hour) {
		t.Fatal("zero window keeps the caller default")
	}
	if !ReleaseCompactable(200000, 200000) || ReleaseCompactable(200000, 199999) {
		t.Fatal("ReleaseCompactable is an at-or-above threshold")
	}
	if ReleaseCompactable(0, 1) {
		t.Fatal("zero threshold never compacts")
	}
}

package agy_test

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
)

// An Assistant conversation's soft window is due at its turns' ends; before an input only close to the hard limit,
// and below the soft window never (#35565).
func TestWarmDueMovesOffTheSendPath(t *testing.T) {
	const soft, window = 400_000, 1_000_000
	ended := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	now := ended.Add(15 * time.Second)
	for _, tc := range []struct {
		name                string
		tokens, window      int
		atTurnEnd, preInput bool
	}{
		{"close to the hard limit", 850_000, window, true, true},
		{"over the soft window", 849_999, window, true, false},
		{"just at the soft window", soft, window, true, false},
		{"below the soft window", soft - 1, window, false, false},
		{"unknown window", 900_000, 0, true, false},
	} {
		if got := agy.WarmDue(soft, tc.tokens, tc.window, ended, now, true); got != tc.atTurnEnd {
			t.Errorf("%s: due at the turn's end = %t, want %t", tc.name, got, tc.atTurnEnd)
		}
		if got := agy.WarmDue(soft, tc.tokens, tc.window, ended, now, false); got != tc.preInput {
			t.Errorf("%s: due before an input = %t, want %t", tc.name, got, tc.preInput)
		}
	}
	if agy.WarmDue(0, 900_000, window, ended, now, true) || agy.WarmDue(0, 900_000, window, ended, now, false) {
		t.Error("a zero soft window (the setting off) was due")
	}
	for at, want := range map[time.Time]bool{
		ended.Add(agy.WarmCompactMaxAge): true, ended.Add(agy.WarmCompactMaxAge + time.Second): false, ended.Add(-time.Second): false,
	} {
		if got := agy.WarmDue(soft, soft, window, ended, at, true); got != want {
			t.Errorf("due %s after the turn's end = %t, want %t", at.Sub(ended), got, want)
		}
	}
	if agy.WarmDue(soft, soft, window, time.Time{}, now, true) {
		t.Error("a row with no last activity was due at a turn's end")
	}
}

func TestQuotaFailureClassification(t *testing.T) {
	for message, want := range map[string]bool{
		"Individual quota reached. Resets in 62h.":                  true,
		"RESOURCE_EXHAUSTED (code 429): Third-party quota reached.": true,
		"HTTP 429 Too Many Requests":                                true,
		"rpc error: code = ResourceExhausted":                       true,
		"usage_limit":                                               true,
		"Payment required for model":                                false,
		"Please sign in":                                            false,
		"Verification Required":                                     false,
		"Request rejected (429) · upstream account capacity is temporarily unavailable": false,
		"Failed to read session 14291": false,
		"disk quota exceeded":          false,
	} {
		if got := agy.QuotaFailure(errors.New(message)); got != want {
			t.Errorf("quota failure for %q = %t, want %t", message, got, want)
		}
	}
}

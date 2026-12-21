package assistantrecovery

import (
	"testing"

	"pgregory.net/rapid"
)

// TestRapidSameModelRetrySpendsOnce verifies each model key gets exactly one
// same-model continuation.
func TestRapidSameModelRetrySpendsOnce(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		retried := map[string]bool{}
		keys := rapid.SliceOfN(rapid.StringMatching(`m-[a-z0-9]{1,6}`), 1, 8).Draw(t, "keys")
		seen := map[string]bool{}
		for _, key := range keys {
			if seen[key] {
				if SameModelRetry(retried, key) {
					t.Fatalf("duplicate key %q retry must stay spent", key)
				}
				continue
			}
			seen[key] = true
			if !SameModelRetry(retried, key) {
				t.Fatalf("first retry for %q must be available", key)
			}
			if SameModelRetry(retried, key) {
				t.Fatalf("second retry for %q must be spent", key)
			}
			if !retried[key] {
				t.Fatalf("key %q not marked spent", key)
			}
		}
	})
}

// TestRapidToolSearchResendIsSingleton verifies the tool-search resend fires
// at most once per chain.
func TestRapidToolSearchResendIsSingleton(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		spent := false
		calls := rapid.IntRange(1, 6).Draw(t, "calls")
		fires := 0
		for i := 0; i < calls; i++ {
			if ToolSearchRetry(&spent) {
				fires++
			}
		}
		if fires != 1 || !spent {
			t.Fatalf("tool-search resend fired %d times across %d calls", fires, calls)
		}
	})
}

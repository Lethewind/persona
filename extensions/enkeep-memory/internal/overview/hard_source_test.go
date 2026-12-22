package overview

import (
	"encoding/json"
	"testing"
)

func TestPatternHardSourceRollbackCompatibility(t *testing.T) {
	// Simulate an older reader that does not know hard_source. Unknown JSON fields
	// must be ignored while the existing hard flag survives.
	type legacyPattern struct {
		Hard bool `json:"hard,omitempty"`
	}
	var old legacyPattern
	if err := json.Unmarshal([]byte(`{"hard":true,"hard_source":"legacy_grandfathered"}`), &old); err != nil {
		t.Fatal(err)
	}
	if !old.Hard {
		t.Fatal("hard flag did not survive decoding into the legacy shape")
	}

	var current Pattern
	if err := json.Unmarshal([]byte(`{"hard":true,"hard_source":"legacy_grandfathered"}`), &current); err != nil {
		t.Fatal(err)
	}
	if !current.Hard || current.HardSource != HardSourceLegacyGrandfathered {
		t.Fatalf("current pattern = hard %t source %q", current.Hard, current.HardSource)
	}
	if HardSourceNone != "" || HardSourceUserConfirmed != "user_confirmed" ||
		HardSourceSeedHard != "seed_hard" || HardSourceLegacyGrandfathered != "legacy_grandfathered" {
		t.Fatal("unexpected hard-source constant values")
	}
}

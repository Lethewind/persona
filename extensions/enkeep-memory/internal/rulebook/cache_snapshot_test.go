package rulebook

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
)

// Synthetic tests for Cache.ActiveSnapshot and Cache.Version.
func TestCacheActiveSnapshotReadOnlyAndInvalidation(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	c := NewCache(DefaultCacheTTL)
	c.now = func() time.Time { return now }

	if snaps, ver := c.ActiveSnapshot(); len(snaps) != 0 || ver != 0 {
		t.Fatalf("empty cache snapshot = (%v, %d), want empty & version 0", snaps, ver)
	}

	expiredAt := now.Add(-time.Hour)
	futureAt := now.Add(24 * time.Hour)
	entries := []hubapi.LedgerEntry{
		{
			ID:     "e-superseded",
			Type:   "rule",
			Text:   "Old watering policy superseded by newer head.",
			Status: "active",
			Tags:   []string{"rulebook:sample-rulebook"},
			Rule:   &hubapi.LedgerRule{Rulebook: "sample-rulebook", Key: "garden.water", Group: "garden"},
		},
		{
			ID:         "e-active-head",
			Type:       "rule",
			Text:       "Water the seedlings before noon in summer.",
			Supersedes: "e-superseded",
			Status:     "active",
			Tags:       []string{"rulebook:sample-rulebook", "garden"},
			ExtID:      "ext-garden-water",
			ExpiresAt:  &futureAt,
			Rule: &hubapi.LedgerRule{
				Rulebook:    "sample-rulebook",
				Key:         "garden.water",
				Group:       "garden",
				CompactText: "Water seedlings before noon.",
			},
		},
		{
			ID:        "e-expired",
			Type:      "rule",
			Text:      "Expired temporary freeze rule.",
			Status:    "active",
			ExpiresAt: &expiredAt,
			Tags:      []string{"rulebook:sample-rulebook"},
			Rule:      &hubapi.LedgerRule{Rulebook: "sample-rulebook", Key: "ops.expired", Group: "ops"},
		},
		{
			ID:     "e-wrong",
			Type:   "rule",
			Text:   "Wrong marked rule.",
			Status: "wrong",
			Tags:   []string{"rulebook:sample-rulebook"},
			Rule:   &hubapi.LedgerRule{Rulebook: "sample-rulebook", Key: "ops.wrong", Group: "ops"},
		},
		{
			ID:     "e-probe",
			Type:   "rule",
			Text:   "Synthetic probe entry.",
			Status: "active",
			Tags:   []string{"rulebook:sample-rulebook", "probe"},
			Rule:   &hubapi.LedgerRule{Rulebook: "sample-rulebook", Key: "ops.probe", Group: "ops"},
		},
	}

	c.SetEntries("sample-rulebook", "all", entries)
	snaps, ver1 := c.ActiveSnapshot()
	if ver1 == 0 {
		t.Fatal("expected Cache.Version to bump after SetEntries")
	}
	if len(snaps) != 1 || snaps[0].ID != "e-active-head" || snaps[0].Rulebook != "sample-rulebook" ||
		snaps[0].Key != "garden.water" || snaps[0].ExtID != "ext-garden-water" ||
		snaps[0].CompactText != "Water seedlings before noon." {
		t.Fatalf("unexpected ActiveSnapshot: %+v", snaps)
	}

	// Snapshot stays defensively isolated if caller mutates Tags.
	snaps[0].Tags[0] = "mutated"
	snapsAgain, verAgain := c.ActiveSnapshot()
	if verAgain != ver1 || snapsAgain[0].Tags[0] != "rulebook:sample-rulebook" {
		t.Fatalf("ActiveSnapshot did not clone Tags defensively: %+v", snapsAgain)
	}

	// Invalidate immediately drops the cached rulebook snapshot and bumps Version.
	c.Invalidate("sample-rulebook")
	snapsAfter, ver2 := c.ActiveSnapshot()
	if ver2 <= ver1 || len(snapsAfter) != 0 {
		t.Fatalf("post-invalidate snapshot = (%+v, ver=%d), want empty & ver > %d", snapsAfter, ver2, ver1)
	}
}

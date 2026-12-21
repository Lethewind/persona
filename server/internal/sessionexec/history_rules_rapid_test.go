package sessionexec

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
	"pgregory.net/rapid"
)

// TestRapidHistoryWindowMembership checks the [Since, Until) half-open window
// invariant against the wire query's own In predicate.
func TestRapidHistoryWindowMembership(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		since := time.Unix(1_700_000_000, 0)
		until := since.Add(time.Duration(rapid.IntRange(1, 100000).Draw(rt, "span")) * time.Second)
		q := historywire.Query{Since: since, Until: until}
		offset := rapid.IntRange(-100, 100100).Draw(rt, "offsetSec")
		at := since.Add(time.Duration(offset) * time.Second)
		got := q.In(at)
		want := !at.IsZero() && at.UnixMilli() >= since.UnixMilli() && at.UnixMilli() < until.UnixMilli()
		if got != want {
			rt.Fatalf("In(%s) offset=%d got %v want %v", at, offset, got, want)
		}
	})
}

// TestRapidInventoryContainsAlias checks the existence predicate against the
// proto alias contract: primary id, alias and shared fork ids all match, an
// unrelated id does not.
func TestRapidInventoryContainsAlias(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		primary := rapid.StringMatching(`[a-z]{8}`).Draw(rt, "primary")
		alias := rapid.StringMatching(`[a-z]{8}`).Draw(rt, "alias")
		other := rapid.StringMatching(`[a-z]{8}`).Draw(rt, "other")
		row := proto.Session{SessionID: primary}
		row.SetAliases([]string{alias})
		list := []proto.Session{row}
		if !InventoryContains(list, primary) {
			rt.Fatal("primary id must match")
		}
		if !InventoryContains(list, alias) {
			rt.Fatal("alias id must match")
		}
		if InventoryContains(list, other) {
			rt.Fatal("unrelated id must not match")
		}
	})
}

// TestRapidPrepareSearchClamps checks the request normalization boundaries:
// defaults, upper clamps and the accepted harness closed set.
func TestRapidPrepareSearchClamps(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		limit := rapid.IntRange(-5, 200).Draw(rt, "limit")
		budgetMS := rapid.IntRange(-5, 20000).Draw(rt, "budgetMS")
		p, err := PrepareSearch("hello world", "claude", limit, budgetMS)
		if err != nil {
			rt.Fatalf("valid request failed: %v", err)
		}
		// The clamp keeps every positive value up to the max and folds only
		// non-positive values to the default.
		wantLimit := limit
		if wantLimit <= 0 {
			wantLimit = SearchDefaultLimit
		} else if wantLimit > SearchMaxLimit {
			wantLimit = SearchMaxLimit
		}
		if p.Limit != wantLimit {
			rt.Fatalf("limit %d clamped to %d, want %d", limit, p.Limit, wantLimit)
		}
		if p.Limit < 1 || p.Limit > SearchMaxLimit {
			rt.Fatalf("limit %d out of bounds", p.Limit)
		}
		// Budget folds non-positive values to the default and caps the large
		// ones at the max; a positive smaller budget is preserved.
		wantBudget := time.Duration(budgetMS) * time.Millisecond
		if wantBudget <= 0 {
			wantBudget = SearchDefaultBudget
		} else if wantBudget > SearchMaxBudget {
			wantBudget = SearchMaxBudget
		}
		if p.Budget != wantBudget {
			rt.Fatalf("budget %dms normalized to %s, want %s", budgetMS, p.Budget, wantBudget)
		}
		if p.Budget <= 0 || p.Budget > SearchMaxBudget {
			rt.Fatalf("budget %s out of bounds", p.Budget)
		}
		if len(p.Words) == 0 {
			rt.Fatal("prepared words must be non-empty for a two-word query")
		}
	})
}

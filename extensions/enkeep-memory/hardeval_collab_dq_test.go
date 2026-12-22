package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
)

// All fixtures are synthetic, neutral English examples with zero personal data.

// The collab decisions-query-sim arm recalls over the hub's complete read: a low-ranked rule pushed past page 1 by
// 600+ higher-ranked entries is still found, the text budget holds, and the resident arm is unaffected.
func TestCollabDecisionsQuerySimRecallsPastPage1(t *testing.T) {
	st, _ := peopleRecallFixture(3, memsrc.MaxLimit+120)
	const target = "w-deploy-window"
	targetText := "Freeze deploys to the canary-ring-x during the weekly maintenance window."
	st.Entries[target] = &entry.Entry{
		ID: target, Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable, Origin: entry.Behavior,
		Type: "procedure", Text: targetText, Count: 1, First: "2026-10-03", Last: "2026-11-09", Tagged: true,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/ops-2", Day: "2026-11-09", Who: entry.WhoSelf, Quote: targetText}},
	}
	v05 := heV05Options{FocusLimit: 25, SourceState: st, IncludePeoplePortraits: true}
	f := heFilter{leak: map[string]bool{}, units: map[string]bool{}}
	const day = "2026-11-15"

	residentBefore := collabMemoriesForRun(st, nil, nil, f, day, evalBudget4K, v05, standingAllocV06)["resident"]

	page1 := collabHubPage1WithV05(st, nil, f, day, evalBudget4K, v05)
	for _, e := range page1 {
		if e.ID == target {
			t.Fatalf("fixture does not push %s past page 1", target)
		}
	}
	if got := hubDecisionsQuery(page1, []string{"canary-ring-x"}, decisionsQueryMaxBytes); got != "" {
		t.Fatalf("page-1 matcher unexpectedly found the target: %q", got)
	}

	cache := newDQPoolCache(nil)
	builds := 0
	build := func() []memsrc.Entry {
		builds++
		return collabHubPoolAllWithV05(st, nil, f, day, evalBudget4K, v05)
	}
	pool := cache.get("4096/"+day, build)
	for range 3 { // the day's incidents and repeats reuse the same pool
		if again := cache.get("4096/"+day, build); len(again) != len(pool) {
			t.Fatalf("cached pool changed size: %d != %d", len(again), len(pool))
		}
	}
	if builds != 1 {
		t.Fatalf("pool built %d times for one day, want 1", builds)
	}

	rec, hits := hubRecallAll(pool, []string{"canary-ring-x"}, decisionsQueryMaxBytes)
	if len(hits) != 1 || hits[0].ID != target || !strings.Contains(rec, "["+target+"]") {
		t.Fatalf("decisions-query-sim missed the past-page-1 target: hits=%v rec=%q", hits, rec)
	}

	// Many matches: the hub's budget over the entries' texts holds, highest scores first.
	_, many := hubRecallAll(pool, []string{"release checklist"}, decisionsQueryMaxBytes)
	used := 0
	for i, h := range many {
		used += len(strings.TrimSpace(h.Text))
		if i > 0 && h.Rank > many[i-1].Rank {
			t.Fatalf("recall not in score order at %d: %d after %d", i, h.Rank, many[i-1].Rank)
		}
	}
	if len(many) < 10 || used > decisionsQueryMaxBytes {
		t.Fatalf("budgeted recall: %d hits using %d B (budget %d)", len(many), used, decisionsQueryMaxBytes)
	}

	if after := collabMemoriesForRun(st, nil, nil, f, day, evalBudget4K, v05, standingAllocV06); after["resident"] != residentBefore {
		t.Fatal("building the complete read changed the resident arm's memory")
	}
}

// A new day replaces the cached pool (one complete read held at a time) and each build is logged.
func TestDQPoolCacheOneDayAtATime(t *testing.T) {
	var log bytes.Buffer
	c := newDQPoolCache(&log)
	n := 0
	mk := func(k int) func() []memsrc.Entry {
		return func() []memsrc.Entry { n++; return make([]memsrc.Entry, k) }
	}
	c.get("4096/2026-11-16", mk(2))
	c.get("4096/2026-11-16", mk(2))
	c.get("4096/2026-11-17", mk(3))
	c.get("4096/2026-11-17", mk(3))
	if n != 2 {
		t.Fatalf("builds = %d, want 2 (one per day)", n)
	}
	if got := strings.Count(log.String(), "decisions-query-sim pool"); got != 2 || !strings.Contains(log.String(), "4096/2026-11-17: 3 entries") {
		t.Fatalf("build log = %q", log.String())
	}
}

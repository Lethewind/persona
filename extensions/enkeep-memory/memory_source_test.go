package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/rulebook"
	"github.com/nwverse/persona/sdk/go/ext"
)

// memory.entries answers from the published snapshot: not_ready before one, another contribution refused, a page
// after; enkeep_rerun_status reads it back as the hub would.
func TestMemoryEntries(t *testing.T) {
	a, st := toolApp(t)
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	_, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 200}))
	var coded *ext.Error
	if !errors.As(err, &coded) || coded.Code != "not_ready" {
		t.Fatalf("before a snapshot: %v", err)
	}
	st.S.Entries = map[string]*entry.Entry{"i-a": {ID: "i-a", Facet: entry.Interaction, Grain: entry.Class, Text: "water the seedlings first",
		Status: entry.Stable, Count: 2, Origin: entry.Behavior,
		Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting}}}
	a.c.Live = &curate.Live{}
	a.c.Publish()
	if _, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": "other", "limit": 200})); err == nil {
		t.Error("another contribution answered")
	}
	if _, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 0})); err == nil {
		t.Error("limit 0 answered")
	}
	out, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 200}))
	r, _ := out.(memsrc.Result)
	// 1 curated entry (i-a, the standing set) + 2 profile summary entries (recalled on their own, after it).
	if err != nil || len(r.Entries) != 3 || r.Entries[0].ID != "i-a" || r.Entries[1].ID != "profile:overview" || r.Entries[2].ID != "profile:interaction" ||
		r.Entries[0].Status != "active" || !r.Entries[0].Standing || r.Entries[1].Standing || !r.Tagged {
		t.Fatalf("page: %+v %v", out, err)
	}
	status, _ := call(t, a, "enkeep_rerun_status", map[string]any{})
	if !strings.Contains(status, "memory.entries: 3 entr(ies) in 1 page(s) of 3 in the pool (3 active, 1 standing), tagged true (1 of the pool read before the 0.2.0-beta.40 tagging rules") {
		t.Fatalf("status: %q", status)
	}
}

// The hub's memory.entries leaves out the candidate and dormant entries the hub would drop (it takes active entries
// only), and enkeep_rerun_status says how many.
func TestMemoryEntriesHubActiveOnly(t *testing.T) {
	a, st := toolApp(t)
	raw := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	st.S.Entries = map[string]*entry.Entry{
		"i-a": {ID: "i-a", Facet: entry.Interaction, Grain: entry.Class, Text: "water the seedlings first",
			Status: entry.Stable, Count: 2, Origin: entry.Behavior,
			Leverage: &entry.Leverage{Reach: entry.ReachCrossProject, Horizon: entry.HorizonLasting}},
		"j-c": {ID: "j-c", Facet: entry.Judgement, Text: "prefer the smaller change", Status: entry.Candidate, Count: 1, Origin: entry.Behavior},
		"j-d": {ID: "j-d", Facet: entry.Judgement, Text: "keep a written plan", Status: entry.Dormant, Count: 2, Origin: entry.Behavior},
	}
	a.c.Live = &curate.Live{}
	a.c.Publish()
	out, err := a.memory(t.Context(), "entries", raw(map[string]any{"contribution": "memory", "limit": 200}))
	r, _ := out.(memsrc.Result)
	if err != nil || r.HasMore {
		t.Fatalf("page: %+v %v", out, err)
	}
	for _, e := range r.Entries {
		if e.ID == "j-c" || e.ID == "j-d" || e.Status != "active" {
			t.Errorf("hub answered %s (%s)", e.ID, e.Status)
		}
	}
	if len(r.Entries) == 0 || r.Entries[0].ID != "i-a" || !r.Entries[0].Standing {
		t.Fatalf("page: %+v", r.Entries)
	}
	status, _ := call(t, a, "enkeep_rerun_status", map[string]any{})
	if !strings.Contains(status, "left out for the hub: 2 candidate or dormant (the hub takes active entries only), 0 past the 25000-entry bound") {
		t.Fatalf("status: %q", status)
	}
}

// TestMemorySourceHubRulebookCacheDedupWiring verifies memory_source.go passes rulebook.Cache's read-only
// active snapshot into standing compilation so Hub managed rulebook duplicates stay 0 in memsrc standing
// while distinct personal rules stand, and cache invalidation immediately reflects changes.
func TestMemorySourceHubRulebookCacheDedupWiring(t *testing.T) {
	a, st := toolApp(t)
	a.openLedger(a.c.St.Dir)
	st.S.Entries = map[string]*entry.Entry{}
	a.c.Live = &curate.Live{}
	a.c.Publish()

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-dup-rb"] = &ledger.LedgerRule{
			ID: "lr-dup-rb", Kind: ledger.KindRule, Scope: "global", Polarity: "route",
			Text: "Water the seedlings before noon in summer.", Status: ledger.StatusActive,
			Origin: ledger.OriginSeedConfirmed, EvidenceCount: 3, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-01",
			PermissionPolarity: entry.PermissionRestrictOrVerify,
		}
		ls.Rules["lr-personal"] = &ledger.LedgerRule{
			ID: "lr-personal", Kind: ledger.KindRule, Scope: "global", Polarity: "communicate",
			Text: "Return every borrowed ladder to the shed with its feet wiped clean.", Status: ledger.StatusActive,
			Origin: ledger.OriginUserAuthored, EvidenceCount: 3, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-01",
			PermissionPolarity: entry.PermissionNeutral,
		}
		return true, nil
	}); err != nil {
		t.Fatalf("ledger update: %v", err)
	}

	// Populate in-memory rulebook.Cache with an active sample-rulebook entry (zero disk copy, zero Hub RPCs).
	svc := rulebook.NewService(nil, nil, nil)
	svc.Cache.SetEntries("sample-rulebook", "active", []hubapi.LedgerEntry{{
		ID:     "hub-rb-1",
		Type:   "rule",
		Text:   "Water the seedlings before noon in summer.",
		Status: "active",
		Tags:   []string{"rulebook:sample-rulebook"},
		Rule:   &hubapi.LedgerRule{Rulebook: "sample-rulebook", Key: "garden.water", Group: "garden"},
	}})
	a.rbMu.Lock()
	a.rb = svc
	a.rbMu.Unlock()

	res, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: memsrc.BudgetTier4K})
	if err != nil {
		t.Fatalf("memoryPage: %v", err)
	}
	standing := map[string]bool{}
	for _, e := range res.Entries {
		if e.ID == "" || e.ID == "hub-rb-1" {
			t.Fatalf("rulebook dedup carrier leaked into memory.entries: %+v", e)
		}
		if e.Standing {
			standing[e.ID] = true
		}
	}
	if standing["lr-dup-rb"] {
		t.Fatalf("managed rulebook duplicate lr-dup-rb must not stand in memory.entries: %v", standing)
	}
	if !standing["lr-personal"] {
		t.Fatalf("personal rule lr-personal must stand in memory.entries: %v", standing)
	}

	// Invalidating rulebook.Cache immediately updates extrasCacheKey and lets lr-dup-rb stand again.
	a.invalidateRulebookCache("sample-rulebook")
	res2, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200, ResidentBytes: memsrc.BudgetTier4K})
	if err != nil {
		t.Fatalf("memoryPage after invalidate: %v", err)
	}
	standing2 := map[string]bool{}
	for _, e := range res2.Entries {
		if e.Standing {
			standing2[e.ID] = true
		}
	}
	if !standing2["lr-dup-rb"] || !standing2["lr-personal"] {
		t.Fatalf("after rulebook cache invalidation expected both rules standing, got %v", standing2)
	}
}

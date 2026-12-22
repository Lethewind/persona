package curate

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestColdTierSettleSubsetStreamingModes verifies streaming settle over cold-tier stores:
//   - under direct unit-test applicability_merge=on, partial settleSubset
//     followed by full settleSubsetStreaming over a cold-tier Store never flips
//     status or widens scopes;
//   - cold birth-channel explicit-global members propagate explicit global;
//   - under applicability_merge=shadow, full settleSubsetStreaming appends a
//     non-zero snapshot (quiet dormancy prevented + class scope diff) and does
//     not accumulate across repeated runs.
func TestColdTierSettleSubsetStreamingModes(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	var activeDays []string
	startDay := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 200; i++ {
		activeDays = append(activeDays, startDay.AddDate(0, 0, i).Format("2006-01-02"))
	}
	activeDays = append(activeDays, "2026-12-06")

	setupColdCurator := func(mode string) *Curator {
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open: %v", err)
		}
		t.Cleanup(func() { _ = st.Close() })
		st.S.ActiveDays = slices.Clone(activeDays)
		st.S.Entries["act-cold-ephem"] = &entry.Entry{
			ID: "act-cold-ephem", Facet: entry.Workflow, Grain: entry.Action, Type: "task_note",
			Text: "Check cold queue metrics", Status: entry.Stable, Origin: entry.Behavior,
			Clock: entry.ClockEphemeral, MemoryClass: entry.ClassEphemeral,
			First: "2026-09-25", Last: "2026-10-01", Count: 2,
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/ce1", Day: "2026-09-25", Who: entry.WhoSelf, Role: "user", Quote: "Check cold queue metrics"},
				{Source: entry.SrcAssistant, Ref: "chats/ce2", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user", Quote: "Check cold queue metrics"},
			},
		}
		st.S.Entries["act-cold-cand-ephem"] = &entry.Entry{
			ID: "act-cold-cand-ephem", Facet: entry.Workflow, Grain: entry.Action, Type: "task_note",
			Text: "Inspect cold candidate queue lag", Status: entry.Candidate, Origin: entry.Behavior,
			Clock: entry.ClockEphemeral, MemoryClass: entry.ClassEphemeral,
			First: "2026-08-01", Last: "2026-08-01", Count: 1,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cce1", Day: "2026-08-01", Who: entry.WhoSelf, Role: "user"}},
		}
		st.S.Entries["act-cold-m1"] = &entry.Entry{
			ID: "act-cold-m1", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Cold member scoped to ProjectAlpha", Status: entry.Candidate, Origin: entry.Behavior,
			Parent: "cls-cold-mix", First: "2026-08-01", Last: "2026-08-01", Count: 1,
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cm1", Day: "2026-08-01", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
		}
		st.S.Entries["act-cold-m2"] = &entry.Entry{
			ID: "act-cold-m2", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Cold member defaulted global", Status: entry.Candidate, Origin: entry.Behavior,
			Parent: "cls-cold-mix", OriginVersion: "daily/21@rules/5",
			First: "2026-08-05", Last: "2026-08-05", Count: 1,
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cm2", Day: "2026-08-05", Who: entry.WhoSelf, Role: "user"}},
		}
		st.S.Entries["cls-cold-mix"] = &entry.Entry{
			ID: "cls-cold-mix", Facet: entry.Interaction, Grain: entry.Class, Type: "diff",
			Text: "Show diff summary before edits", Status: entry.Stable, Origin: entry.Behavior,
			Members: []string{"act-cold-m1", "act-cold-m2"}, First: "2026-08-01", Last: "2026-08-05", Count: 2,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		}
		// Second class mixing a cold concrete member (act-cold-m1) with a live explicit-global birth-channel member (SelfReport).
		st.S.Entries["act-cold-eg"] = &entry.Entry{
			ID: "act-cold-eg", Facet: entry.Interaction, Grain: entry.Action,
			Text: "Explicit global cold member", Status: entry.Candidate, Origin: entry.SelfReport,
			Parent: "cls-cold-eg", First: "2026-08-05", Last: "2026-08-05", Count: 1,
			Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/self", Day: "2026-08-05", Who: entry.WhoSelf, Role: "user"}},
		}
		st.S.Entries["cls-cold-eg"] = &entry.Entry{
			ID: "cls-cold-eg", Facet: entry.Interaction, Grain: entry.Class, Type: "verify",
			Text: "Verify state everywhere", Status: entry.Stable, Origin: entry.Behavior,
			Members: []string{"act-cold-m1", "act-cold-eg"}, First: "2026-08-01", Last: "2026-08-05", Count: 2,
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		}
		st.Lock()
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatalf("Save before Retier: %v", err)
		}
		if err := st.Retier("2026-12-06"); err != nil {
			st.Unlock()
			t.Fatalf("Retier: %v", err)
		}
		st.Unlock()
		if err := st.Close(); err != nil {
			t.Fatalf("Close after Retier: %v", err)
		}
		st2, err := store.Open(dir)
		if err != nil {
			t.Fatalf("reopen store with cold tier: %v", err)
		}
		t.Cleanup(func() { _ = st2.Close() })
		if !st2.S.HasColdStore() || st2.ColdLoaded() {
			t.Fatalf("expected unloaded cold tier: HasColdStore=%v ColdLoaded=%v", st2.S.HasColdStore(), st2.ColdLoaded())
		}
		cfg := Defaults()
		cfg.Language = "en"
		cfg.ApplicabilityMerge = mode
		c := &Curator{St: st2, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return fixedNow }}
		return c
	}

	// 1. Direct unit-test On mode: partial settle -> full streaming settle MUST NOT flip status or widen scopes.
	{
		c := setupColdCurator(ApplicabilityMergeOn)
		c.St.Lock()
		run1 := &store.Run{ID: "partial-on", Counts: map[string]int{}}
		c.settleSubsetStreaming("2026-12-06", run1, map[string]bool{"act-cold-ephem": true, "cls-cold-mix": true, "cls-cold-eg": true})
		if c.St.S.Entries["act-cold-ephem"].Status != entry.Stable {
			c.St.Unlock()
			t.Fatalf("partial settle flipped ephemeral to %q", c.St.S.Entries["act-cold-ephem"].Status)
		}
		if hasGlobalScope(c.St.S.Entries["cls-cold-mix"].Scopes) {
			c.St.Unlock()
			t.Fatalf("partial settle widened cls-cold-mix to global: %+v", c.St.S.Entries["cls-cold-mix"].Scopes)
		}
		if !hasGlobalScope(c.St.S.Entries["cls-cold-eg"].Scopes) || !hasConcreteScope(c.St.S.Entries["cls-cold-eg"].Scopes) {
			c.St.Unlock()
			t.Fatalf("cold explicit-global member should preserve union [global, project:ProjectAlpha], got %+v", c.St.S.Entries["cls-cold-eg"].Scopes)
		}

		// Now run full streaming settle (onlyIDs == nil).
		run2 := &store.Run{ID: "full-on", Counts: map[string]int{}}
		c.settleSubsetStreaming("2026-12-06", run2, nil)
		c.St.Unlock()
		if c.St.S.Entries["act-cold-ephem"].Status != entry.Stable {
			t.Fatalf("full streaming settle flipped ephemeral to %q", c.St.S.Entries["act-cold-ephem"].Status)
		}
		if hasGlobalScope(c.St.S.Entries["cls-cold-mix"].Scopes) {
			t.Fatalf("full streaming settle widened cls-cold-mix to global: %+v", c.St.S.Entries["cls-cold-mix"].Scopes)
		}
	}

	// 1b. Fresh unloaded cold store: full streaming settle FIRST (members strictly cold -> exercises coldLeaves.explicitGlobal).
	{
		c := setupColdCurator(ApplicabilityMergeOn)
		c.St.Lock()
		c.settleSubsetStreaming("2026-12-06", &store.Run{ID: "full-cold-first", Counts: map[string]int{}}, nil)
		c.St.Unlock()
		if c.St.S.Entries["act-cold-ephem"].Status != entry.Stable {
			t.Fatalf("cold-first full settle flipped ephemeral to %q", c.St.S.Entries["act-cold-ephem"].Status)
		}
		if hasGlobalScope(c.St.S.Entries["cls-cold-mix"].Scopes) {
			t.Fatalf("cold-first full settle widened cls-cold-mix to global: %+v", c.St.S.Entries["cls-cold-mix"].Scopes)
		}
		if !hasGlobalScope(c.St.S.Entries["cls-cold-eg"].Scopes) || !hasConcreteScope(c.St.S.Entries["cls-cold-eg"].Scopes) {
			t.Fatalf("cold-first full settle lost explicit-global union on cls-cold-eg: %+v", c.St.S.Entries["cls-cold-eg"].Scopes)
		}
	}

	// 2. Shadow mode: full streaming settle emits non-zero snapshot (quiet dormancy + class scope diff)
	//    and repeating it does NOT accumulate counts.
	{
		c := setupColdCurator(ApplicabilityMergeShadow)
		run1 := &store.Run{ID: "full-sh-1", Counts: map[string]int{}}
		run2 := &store.Run{ID: "full-sh-2", Counts: map[string]int{}}
		c.St.Lock()
		c.settleSubsetStreaming("2026-12-06", run1, nil)
		c.settleSubsetStreaming("2026-12-06", run2, nil)
		c.St.Unlock()
		for _, r := range []*store.Run{run1, run2} {
			if got, ok := r.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("streaming run %s: expected shadow_decision_panic=0, got %+v", r.ID, r.Counts)
			}
		}

		shadowPath := filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile)
		snaps := readJSONLLines[CurateShadowSnapshot](t, shadowPath)
		if len(snaps) != 2 {
			t.Fatalf("expected 2 shadow snapshots from 2 full streaming runs, got %d", len(snaps))
		}
		if snaps[0].Kind != "run_summary" || snaps[0].QuietDormancyPreventedTotal < 1 || snaps[0].ClassScopeDiffs < 1 {
			t.Fatalf("expected non-zero quiet dormancy and class scope diff in streaming shadow snapshot, got %+v", snaps[0])
		}
		if snaps[0].ShadowDecisionPanics == nil || *snaps[0].ShadowDecisionPanics != 0 ||
			snaps[1].ShadowDecisionPanics == nil || *snaps[1].ShadowDecisionPanics != 0 {
			t.Fatalf("expected shadow_decision_panic=0 in streaming shadow snapshots, got %+v", snaps)
		}
		if snaps[0].QuietDormancyPreventedTotal != snaps[1].QuietDormancyPreventedTotal {
			t.Fatalf("streaming shadow counts must not accumulate: %d vs %d", snaps[0].QuietDormancyPreventedTotal, snaps[1].QuietDormancyPreventedTotal)
		}
	}
}

// TestExplicitGlobalLiveChannelsAndEnvCoercion verifies:
//   - empty-scope SelfReport / FromOnboarding returns EntryHasExplicitGlobal=false,
//     while global-scope SelfReport (even ScopeDefaulted=true) returns true;
//   - merging empty-scope SelfReport + defaulted-global Behavior never forges
//     explicit global or writes any applies:* flags;
//   - current-system (persona) confirmed global Seed yields TriUnlimited live,
//     whereas legacy/external-platform confirmed global Seed evaluates standalone
//     as TriUnstated with provenance citation (zero applies:* flags in all modes);
//   - ENKEEP_APPLICABILITY_MERGE=on coerces curate to shadow and increments the
//     coercion warning counter + run count.
func TestExplicitGlobalLiveChannelsAndEnvCoercion(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	// 1. Empty-scope SelfReport vs global-scope SelfReport.
	aboutEmpty := &entry.Entry{
		ID: "ab-empty", Facet: entry.Interaction, Grain: entry.Action,
		Text: "Keep tomato stakes upright", Origin: entry.SelfReport,
		Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/self", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user"}},
	}
	if EntryHasExplicitGlobal(aboutEmpty) {
		t.Fatal("empty-scope SelfReport must have EntryHasExplicitGlobal=false")
	}

	aboutGlobalDefaulted := &entry.Entry{
		ID: "ab-glob-def", Facet: entry.Interaction, Grain: entry.Action, Count: 1,
		Text: "Keep tomato stakes upright", Origin: entry.SelfReport,
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
		Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/self", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user"}},
	}
	if !EntryHasExplicitGlobal(aboutGlobalDefaulted) {
		t.Fatal("global-scope SelfReport (even ScopeDefaulted=true) must have EntryHasExplicitGlobal=true")
	}

	// 2. Real c.Merge (both directions) AND real c.Observe (both directions) of an
	//    empty-scope SelfReport/FromOnboarding entry with a defaulted-global Behavior
	//    entry MUST NOT forge EntryHasExplicitGlobal=true or TriUnlimited: any
	//    non-birth-channel evidence row disqualifies birth-channel explicit global.
	for _, birthKind := range []struct {
		name   string
		origin entry.Origin
		src    string
		ref    string
	}{
		{"self_report", entry.SelfReport, entry.SrcAbout, "about/me"},
		{"onboarding", entry.FromOnboarding, "", "onboarding/interaction"},
	} {
		mkBirthEmpty := func(id, text string) *entry.Entry {
			return &entry.Entry{
				ID: id, Facet: entry.Interaction, Grain: entry.Action, Text: text,
				Status: entry.Stable, Origin: birthKind.origin,
				First: "2026-11-01", Last: "2026-11-01", Count: 1,
				Evidence: []entry.Evidence{{Source: birthKind.src, Ref: birthKind.ref, Day: "2026-11-01", Who: entry.WhoSelf, Role: "user", Quote: text}},
			}
		}
		mkDefBeh := func(id, text string) *entry.Entry {
			return &entry.Entry{
				ID: id, Facet: entry.Interaction, Grain: entry.Action, Text: text,
				Status: entry.Candidate, Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				First: "2026-11-05", Last: "2026-11-05", Count: 1,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/beh-1", Day: "2026-11-05", Workspace: "WorkspaceW", Who: entry.WhoSelf, Role: "user", Quote: text}},
			}
		}
		// 2a. Real c.Merge in both directions (Behavior into Birth, and Birth into Behavior).
		for _, dir := range []struct {
			label      string
			into, from *entry.Entry
		}{
			{"beh_into_birth", mkBirthEmpty("m-birth", "Stake the dahlias early"), mkDefBeh("m-beh", "Stake the dahlias early too")},
			{"birth_into_beh", mkDefBeh("m-beh2", "Stake the dahlias early"), mkBirthEmpty("m-birth2", "Stake the dahlias early too")},
		} {
			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
			c.Now = func() time.Time { return fixedNow }
			c.St.S.Entries[dir.into.ID] = dir.into
			c.St.S.Entries[dir.from.ID] = dir.from
			err := c.Merge(dir.from.ID, dir.into.ID, "cross-channel merge", "run-cc")
			if dir.label == "birth_into_beh" {
				if err == nil {
					t.Fatalf("%s/%s: expected userTouched(from) to reject merging birth entry away", birthKind.name, dir.label)
				}
				if EntryHasExplicitGlobal(c.St.S.Entries[dir.into.ID]) || EntryHasExplicitGlobal(c.St.S.Entries[dir.from.ID]) {
					t.Fatalf("%s/%s: neither entry may evaluate EntryHasExplicitGlobal=true", birthKind.name, dir.label)
				}
				continue
			}
			if err != nil {
				t.Fatalf("%s/%s: Merge: %v", birthKind.name, dir.label, err)
			}
			got := c.St.S.Entries[dir.into.ID]
			if EntryHasExplicitGlobal(got) {
				t.Fatalf("%s/%s: real Merge forged EntryHasExplicitGlobal=true on %+v", birthKind.name, dir.label, got)
			}
			if !EntryLegacyDefaultGlobal(got) {
				t.Fatalf("%s/%s: expected EntryLegacyDefaultGlobal=true after cross-channel merge", birthKind.name, dir.label)
			}
			app := settle.ComputeApplicability(settle.ApplicabilityFromEntry(got, EntryLegacyDefaultGlobal(got), nil, nil))
			if app.Place.Value != settle.TriUnstated {
				t.Fatalf("%s/%s: Place.Value = %q, want unstated", birthKind.name, dir.label, app.Place.Value)
			}
		}
		// 2b. Real c.Observe path (both arrival orders: empty-scope birth first, then defaulted-global Behavior; and reverse).
		for _, birthFirst := range []bool{true, false} {
			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
			c.Now = func() time.Time { return fixedNow }
			const txt = "Keep tomato stakes tied and upright"
			var id string
			if birthFirst {
				id = c.Observe(mkBirthEmpty("", txt), "r-obs")
				c.Observe(mkDefBeh("", txt), "r-obs")
			} else {
				id = c.Observe(mkDefBeh("", txt), "r-obs")
				c.Observe(mkBirthEmpty("", txt), "r-obs")
			}
			got := c.St.S.Entries[id]
			if EntryHasExplicitGlobal(got) {
				t.Fatalf("%s/observe(birthFirst=%v): forged EntryHasExplicitGlobal=true on %+v", birthKind.name, birthFirst, got)
			}
			if !EntryLegacyDefaultGlobal(got) {
				t.Fatalf("%s/observe(birthFirst=%v): expected EntryLegacyDefaultGlobal=true", birthKind.name, birthFirst)
			}
			app := settle.ComputeApplicability(settle.ApplicabilityFromEntry(got, EntryLegacyDefaultGlobal(got), nil, nil))
			if app.Place.Value != settle.TriUnstated {
				t.Fatalf("%s/observe(birthFirst=%v): Place.Value = %q, want unstated", birthKind.name, birthFirst, app.Place.Value)
			}
		}
	}

	// 2c. Class entry with empty-scope SelfReport member + defaulted-global member -> NOT explicit global.
	clsSt := &store.State{Entries: map[string]*entry.Entry{
		"m-about-empty": aboutEmpty,
		"m-def-global": {
			ID: "m-def-global", Facet: entry.Interaction, Grain: entry.Action,
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
		},
		"cls-bad": {
			ID: "cls-bad", Facet: entry.Interaction, Grain: entry.Class,
			Origin: entry.Behavior, OriginVersion: ConsolidatePrompt,
			Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
			Members: []string{"m-about-empty", "m-def-global"},
		},
	}}
	if EntryHasExplicitGlobalInState(clsSt, clsSt.Entries["cls-bad"]) {
		t.Fatal("class with empty-scope SelfReport + defaulted-global members must NOT be explicit global")
	}
	if !EntryLegacyDefaultGlobalInState(clsSt, clsSt.Entries["cls-bad"]) {
		t.Fatal("class with empty-scope SelfReport + defaulted-global members must be LegacyDefaultGlobal=true")
	}

	// 2d. History-channel behavior sighting (default-global) merged onto an
	//     empty-scope SelfReport host via real Observe and real Merge MUST stay
	//     "unknown" (history rows are checked by the same birth-channel rule).
	//     By contrast, a history-era row from the about/ channel itself alongside
	//     a live about/ row still qualifies, while truncated or empty evidence
	//     conservatively returns false.
	{
		mkAboutEmptyHost := func(id, txt string) *entry.Entry {
			return &entry.Entry{
				ID: id, Facet: entry.Interaction, Grain: entry.Action,
				Text: txt, Status: entry.Stable, Origin: entry.SelfReport,
				First: "2026-11-01", Last: "2026-11-01", Count: 1,
				Evidence: []entry.Evidence{{
					Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-01",
					Who: entry.WhoSelf, Role: "user", Quote: txt,
				}},
			}
		}
		mkHistBeh := func(id, txt string) *entry.Entry {
			return &entry.Entry{
				ID: id, Facet: entry.Interaction, Grain: entry.Action,
				Text: txt, Status: entry.Candidate, Origin: entry.Behavior, OriginVersion: "history/21@rules/5",
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				First: "2024-06-01", Last: "2024-06-01", Count: 1,
				Evidence: []entry.Evidence{{
					Source: entry.SrcChat, Ref: "chats/hist-1", Day: "2024-06-01",
					Era: entry.EraHistory, Who: entry.WhoSelf, Role: "user", Quote: txt,
				}},
			}
		}
		// Real Observe path: about-me empty-scope host + history-channel default-global behavior sighting.
		cObs, _ := newCurator(t, nil, "shadow")
		cObs.Cfg.Language = "en"
		cObs.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
		cObs.Now = func() time.Time { return fixedNow }
		const histTxt = "State assumptions before running migrations"
		hid := cObs.Observe(mkAboutEmptyHost("", histTxt), "r-hist-obs")
		cObs.Observe(mkHistBeh("", histTxt), "r-hist-obs")
		gotObs := cObs.St.S.Entries[hid]
		if EntryHasExplicitGlobal(gotObs) {
			t.Fatalf("about-me empty host + history behavior Observe forged EntryHasExplicitGlobal=true on %+v", gotObs)
		}
		if app := settle.ComputeApplicability(settle.ApplicabilityFromEntry(gotObs, EntryLegacyDefaultGlobal(gotObs), nil, nil)); app.Place.Value != settle.TriUnstated {
			t.Fatalf("about-me empty host + history behavior Observe Place.Value = %q, want unstated", app.Place.Value)
		}
		// Real Merge path: history-channel behavior merged into about-me empty-scope host.
		cMrg, _ := newCurator(t, nil, "shadow")
		cMrg.Cfg.Language = "en"
		cMrg.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
		cMrg.Now = func() time.Time { return fixedNow }
		cMrg.St.S.Entries["hm-about"] = mkAboutEmptyHost("hm-about", "List migration assumptions")
		cMrg.St.S.Entries["hm-hist"] = mkHistBeh("hm-hist", "List all migration assumptions")
		if err := cMrg.Merge("hm-hist", "hm-about", "history cross-channel merge", "r-hist-mrg"); err != nil {
			t.Fatalf("Merge history behavior into about-me host: %v", err)
		}
		gotMrg := cMrg.St.S.Entries["hm-about"]
		if EntryHasExplicitGlobal(gotMrg) {
			t.Fatalf("about-me empty host + history behavior Merge forged EntryHasExplicitGlobal=true on %+v", gotMrg)
		}
		if app := settle.ComputeApplicability(settle.ApplicabilityFromEntry(gotMrg, EntryLegacyDefaultGlobal(gotMrg), nil, nil)); app.Place.Value != settle.TriUnstated {
			t.Fatalf("about-me empty host + history behavior Merge Place.Value = %q, want unstated", app.Place.Value)
		}
		// History-era row from the birth channel itself ("about/") alongside a live about/ row still qualifies when Count matches non-history sightings (Count=1).
		aboutWithOwnHist := &entry.Entry{
			ID: "ab-own-hist", Facet: entry.Interaction, Grain: entry.Action,
			Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Count: 1,
			Evidence: []entry.Evidence{
				{Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user"},
				{Source: entry.SrcAbout, Ref: "about/me-legacy", Day: "2024-06-01", Era: entry.EraHistory, Who: entry.WhoSelf, Role: "user"},
			},
		}
		if !EntryHasExplicitGlobal(aboutWithOwnHist) {
			t.Fatal("SelfReport with only about/ rows (1 live + 1 history-era about/ row, Count=1) must still qualify as explicit global")
		}
		// History-era row must NOT inflate the non-history retained count to mask a truncated sighting (Count=2 with only 1 live + 1 history row -> false).
		aboutHistMasksTrunc := &entry.Entry{
			ID: "ab-hist-trunc", Facet: entry.Interaction, Grain: entry.Action,
			Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Count: 2,
			Evidence: []entry.Evidence{
				{Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user"},
				{Source: entry.SrcAbout, Ref: "about/me-legacy", Day: "2024-06-01", Era: entry.EraHistory, Who: entry.WhoSelf, Role: "user"},
			},
		}
		if EntryHasExplicitGlobal(aboutHistMasksTrunc) {
			t.Fatal("SelfReport with Count=2, 1 live row, and 1 history row must return false (history row cannot mask truncated live sighting)")
		}
		// Any row missing Ref (even with valid Source=S7 and Count=1) must return false.
		aboutEmptyRef := &entry.Entry{
			ID: "ab-empty-ref", Facet: entry.Interaction, Grain: entry.Action,
			Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Count:    1,
			Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user"}},
		}
		if EntryHasExplicitGlobal(aboutEmptyRef) {
			t.Fatal("SelfReport with Source=S7, empty Ref, and Count=1 must conservatively return false")
		}
		// Any row missing Day must return false.
		aboutEmptyDay := &entry.Entry{
			ID: "ab-empty-day", Facet: entry.Interaction, Grain: entry.Action,
			Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Count:    1,
			Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/me", Day: "", Who: entry.WhoSelf, Role: "user"}},
		}
		if EntryHasExplicitGlobal(aboutEmptyDay) {
			t.Fatal("SelfReport with empty Day must conservatively return false")
		}
		// Missing Count (Count=0) cannot verify truncation -> conservatively return false.
		aboutZeroCount := &entry.Entry{
			ID: "ab-zero-count", Facet: entry.Interaction, Grain: entry.Action,
			Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Count:    0,
			Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user"}},
		}
		if EntryHasExplicitGlobal(aboutZeroCount) {
			t.Fatal("SelfReport with Count=0 must conservatively return false")
		}
		// Truncated evidence (Count > retained distinct non-history sightings) and empty evidence conservatively return false.
		aboutTrunc := &entry.Entry{
			ID: "ab-trunc", Facet: entry.Interaction, Grain: entry.Action,
			Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Count:    61,
			Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/me", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user"}},
		}
		if EntryHasExplicitGlobal(aboutTrunc) {
			t.Fatal("SelfReport with truncated sightings (Count > retained sightings) must conservatively return false")
		}
		aboutNoEv := &entry.Entry{
			ID: "ab-no-ev", Facet: entry.Interaction, Grain: entry.Action,
			Origin: entry.SelfReport, Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		}
		if EntryHasExplicitGlobal(aboutNoEv) {
			t.Fatal("SelfReport with empty Evidence must conservatively return false")
		}
	}

	// 3. ImportSeeds writes ZERO applies:* flags under all modes; current-system
	//    (persona) confirmed global seed evaluates live as TriUnlimited, whereas
	//    legacy/external-platform confirmed global seed evaluates standalone as
	//    TriUnstated with provenance citation.
	seedStub := stubModelFunc(func(_ context.Context, _ model.Request) (model.Response, error) {
		return model.Response{Text: `{"items":[{"i":0,"category":""},{"i":1,"category":""}]}`, Model: "stub"}, nil
	})
	for _, mode := range []string{ApplicabilityMergeOff, ApplicabilityMergeShadow, ApplicabilityMergeOn} {
		c, _ := newCurator(t, seedStub, "shadow")
		c.Cfg.Language = "en"
		c.Cfg.ApplicabilityMerge = mode
		c.Now = func() time.Time { return fixedNow }
		rep, err := c.ImportSeeds(context.Background(), SeedFormat{
			Source: settle.SystemPersona,
			Items: []SeedItem{
				{ID: "sg-1", Kind: "rule", Text: "Always label jam jars with the date", Scope: "global", Confirmed: "2026-11-01", TrustLevel: entry.SeedTrustUserConfirmed},
				{ID: "sp-1", Kind: "rule", Text: "Use alpha staging checks", Scope: "project:ProjectAlpha", Confirmed: "2026-11-01", TrustLevel: entry.SeedTrustUserConfirmed},
			},
		}, true, 0)
		if err != nil {
			t.Fatalf("ImportSeeds(%s): %v", mode, err)
		}
		var eGlob, eProj *entry.Entry
		for _, it := range rep.Items {
			if it.ID == "sg-1" {
				eGlob = c.St.S.Entries[it.Entry]
			}
			if it.ID == "sp-1" {
				eProj = c.St.S.Entries[it.Entry]
			}
		}
		for _, f := range append(slices.Clone(eGlob.Flags), eProj.Flags...) {
			if strings.HasPrefix(f, "applies:") {
				t.Fatalf("mode=%s ImportSeeds wrote unexpected applies:* flag %q", mode, f)
			}
		}
		if !EntryHasExplicitGlobal(eGlob) || EntryLegacyDefaultGlobal(eGlob) {
			t.Fatalf("mode=%s current-system confirmed global seed must evaluate explicit global live", mode)
		}
		appGlob := settle.ComputeApplicability(settle.ApplicabilityFromEntry(eGlob, EntryLegacyDefaultGlobal(eGlob), nil, nil))
		if appGlob.Place.Value != settle.TriUnlimited {
			t.Fatalf("mode=%s current-system confirmed global seed Place = %q, want unlimited", mode, appGlob.Place.Value)
		}
		if EntryHasExplicitGlobal(eProj) {
			t.Fatalf("mode=%s project seed must not evaluate explicit global", mode)
		}
	}

	// Legacy/external-platform confirmed global seed: NO applies:* flag, live Place == TriUnstated with citation.
	{
		c, _ := newCurator(t, seedStub, "shadow")
		c.Cfg.Language = "en"
		c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
		c.Now = func() time.Time { return fixedNow }
		rep, err := c.ImportSeeds(context.Background(), SeedFormat{
			Source: "legacy_platform",
			Items: []SeedItem{
				{ID: "ext-1", Kind: "rule", Text: "Keep external archive guidance explicit", Scope: "global", Confirmed: "2026-11-01", TrustLevel: entry.SeedTrustUserConfirmed},
				{ID: "ext-2", Kind: "rule", Text: "Keep external project guidance explicit", Scope: "project:ProjectAlpha", Confirmed: "2026-11-01", TrustLevel: entry.SeedTrustUserConfirmed},
			},
		}, true, 0)
		if err != nil {
			t.Fatalf("ImportSeeds legacy_platform: %v", err)
		}
		eExt := c.St.S.Entries[rep.Items[0].Entry]
		for _, f := range eExt.Flags {
			if strings.HasPrefix(f, "applies:") {
				t.Fatalf("legacy-platform seed must NOT write applies:* flags: %v", eExt.Flags)
			}
		}
		if EntryHasExplicitGlobal(eExt) {
			t.Fatal("legacy-platform confirmed global seed must have EntryHasExplicitGlobal=false")
		}
		if !EntryLegacyDefaultGlobal(eExt) {
			t.Fatal("legacy-platform confirmed global seed must have EntryLegacyDefaultGlobal=true")
		}
		app := settle.ComputeApplicability(settle.ApplicabilityFromEntry(eExt, EntryLegacyDefaultGlobal(eExt), nil, nil))
		if app.Place.Value != settle.TriUnstated {
			t.Fatalf("legacy-platform confirmed global seed standalone Place = %q, want unstated", app.Place.Value)
		}
		m := settle.Match(app, settle.SessionFacts{
			Place: settle.Place{System: settle.SystemPersona, Project: "ProjectAlpha"},
			Now:   "2026-12-06",
		})
		if !m.Shown || !m.Cite {
			t.Fatalf("legacy-platform global seed in Persona must be shown WITH provenance citation, got %+v", m)
		}
	}

	// 4. ENKEEP_APPLICABILITY_MERGE=on coerces curate runtime to shadow, runs legacy
	//    thresholds as effective, writes shadow JSONL, and records warning count.
	{
		t.Setenv(ApplicabilityMergeEnv, "on")
		beforeCount := ApplicabilityMergeOnCoercedCount()
		var activeDays []string
		startDay := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
		for i := 0; i < 200; i++ {
			activeDays = append(activeDays, startDay.AddDate(0, 0, i).Format("2006-01-02"))
		}
		activeDays = append(activeDays, "2026-12-06")

		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Cfg.ApplicabilityMerge = ApplicabilityMergeOff
		c.Now = func() time.Time { return fixedNow }
		c.St.S.ActiveDays = activeDays
		c.St.S.Entries["ephem-env"] = &entry.Entry{
			ID: "ephem-env", Facet: entry.Workflow, Grain: entry.Action, Type: "task_note",
			Text: "Check staging queue metrics", Status: entry.Stable, Origin: entry.Behavior,
			Clock: entry.ClockEphemeral, MemoryClass: entry.ClassEphemeral,
			First: "2026-09-25", Last: "2026-10-01", Count: 2,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/env1", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user"}},
		}
		run := &store.Run{ID: "env-on-coerced", Counts: map[string]int{}}
		c.settleAll("2026-12-06", run)

		if c.St.S.Entries["ephem-env"].Status != entry.Dormant {
			t.Fatalf("env=on must execute shadow (legacy Dormant effective), got %q", c.St.S.Entries["ephem-env"].Status)
		}
		if ApplicabilityMergeOnCoercedCount() <= beforeCount {
			t.Fatalf("ApplicabilityMergeOnCoercedCount did not increment: before=%d after=%d", beforeCount, ApplicabilityMergeOnCoercedCount())
		}
		if run.Counts["applicability_merge_on_coerced_to_shadow"] < 1 || run.Counts["applicability_merge_on_coerced_env"] < 1 {
			t.Fatalf("run.Counts missing env coercion counts: %+v", run.Counts)
		}
		if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
			t.Fatalf("expected shadow_decision_panic=0, got %+v", run.Counts)
		}
		snaps := readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
		if len(snaps) != 1 || snaps[0].Kind != "run_summary" || snaps[0].QuietDormancyPreventedTotal != 1 ||
			snaps[0].ShadowDecisionPanics == nil || *snaps[0].ShadowDecisionPanics != 0 {
			t.Fatalf("expected 1 run_summary shadow snapshot from env=on coercion, got %+v", snaps)
		}

		// Config-source coercion counter and run.Counts key are tracked distinctly from env.
		t.Setenv(ApplicabilityMergeEnv, "")
		beforeCfg := ApplicabilityMergeOnCoercedConfigCount()
		RecordApplicabilityMergeConfigCoercion()
		if ApplicabilityMergeOnCoercedConfigCount() != beforeCfg+1 {
			t.Fatalf("ApplicabilityMergeOnCoercedConfigCount did not increment")
		}
		cCfg, _ := newCurator(t, nil, "shadow")
		cCfg.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
		cCfg.Cfg.ApplicabilityMergeCoercedFromConfig = true
		runCfg := &store.Run{ID: "cfg-on-coerced", Counts: map[string]int{}}
		cCfg.settleAll("2026-12-06", runCfg)
		if runCfg.Counts["applicability_merge_on_coerced_to_shadow"] < 1 || runCfg.Counts["applicability_merge_on_coerced_config"] < 1 {
			t.Fatalf("runCfg.Counts missing config coercion counts: %+v", runCfg.Counts)
		}
	}
}

type stubModelFunc func(ctx context.Context, r model.Request) (model.Response, error)

func (f stubModelFunc) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

// TestDecideApplicabilityMergeFiveSceneProperty verifies the applicability merge safety properties:
//   - unresolved-name counterexample (Alpha in main vs defaulted global in W) is kept separate;
//   - cross-system unresolved-name counterexample (both Alpha, different systems) is kept separate;
//   - PersonFact is exempt from unresolved-name separation;
//   - across all 11 table rows and 6 scenes, for both KnownProjects=nil and
//     KnownProjects=["Alpha","WS1","WS2"], whenever DecideApplicabilityMerge
//     approves a merge (with KnownProjects=nil), the merged candidate matches
//     neither wider nor narrower than wider(A, B) at every scene.
func TestDecideApplicabilityMergeFiveSceneProperty(t *testing.T) {
	mkEntry := func(id string, origin entry.Origin, scopes []entry.Scope, def bool, evs []entry.Evidence) *entry.Entry {
		return &entry.Entry{
			ID: id, Facet: entry.Interaction, Grain: entry.Action, Count: len(evs),
			Text: "Follow deployment checklist", Origin: origin, OriginVersion: "daily/21@rules/5",
			Scopes: scopes, ScopeDefaulted: def, Evidence: evs,
		}
	}

	// 1. Direct counterexample 1: Alpha only in Scopes (main dialogue evidence) + defaulted global in W -> KEPT SEPARATE.
	alphaUnresMain := mkEntry("unres-alpha-main", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeProject, Name: "Alpha"}}, false,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/m1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	)
	defInW := mkEntry("def-in-w", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeGlobal}}, true,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/ws1", Day: "2026-12-02", Space: "work", Workspace: "WS1", Who: entry.WhoSelf, Role: "user"}},
	)
	d1 := DecideApplicabilityMerge(alphaUnresMain, defInW, ApplicabilityMergeOptions{})
	d1Rev := DecideApplicabilityMerge(defInW, alphaUnresMain, ApplicabilityMergeOptions{})
	if d1.Merge || d1Rev.Merge || d1.Reason != KeepSeparatePostCheckMismatch || d1Rev.Reason != KeepSeparatePostCheckMismatch {
		t.Fatalf("unresolved Alpha + defaulted W must stay separate both ways: fwd=(%v,%s) rev=(%v,%s)", d1.Merge, d1.Reason, d1Rev.Merge, d1Rev.Reason)
	}
	if EntryDecisionSignature(alphaUnresMain, ApplicabilityMergeOptions{}) == EntryDecisionSignature(defInW, ApplicabilityMergeOptions{}) {
		t.Fatal("EntryDecisionSignature must distinguish unresolved project scope names")
	}

	// 2. Direct counterexample 2: both carry unresolved Alpha, but evidence on DIFFERENT systems -> KEPT SEPARATE.
	alphaSys2 := mkEntry("unres-alpha-sys2", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeProject, Name: "Alpha"}}, false,
		[]entry.Evidence{{Source: "feishu", Ref: "feishu/c1", Day: "2026-12-02", Space: "work", Workspace: "WS1", Who: entry.WhoSelf, Role: "user"}},
	)
	d2 := DecideApplicabilityMerge(alphaUnresMain, alphaSys2, ApplicabilityMergeOptions{})
	d2Rev := DecideApplicabilityMerge(alphaSys2, alphaUnresMain, ApplicabilityMergeOptions{})
	if d2.Merge || d2Rev.Merge || d2.Reason != KeepSeparatePostCheckMismatch || d2Rev.Reason != KeepSeparatePostCheckMismatch {
		t.Fatalf("cross-system unresolved Alpha must stay separate both ways: fwd=(%v,%s) rev=(%v,%s)", d2.Merge, d2.Reason, d2Rev.Merge, d2Rev.Reason)
	}

	// 3. PersonFact is exempt from unresolved project name separation.
	pfA := &entry.Entry{
		ID: "pf-a", Facet: entry.Persona, Grain: entry.Action, Type: "role",
		Text: "User holds placeholder role A", Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "Alpha"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/pf1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "I hold placeholder role A"}},
	}
	pfB := &entry.Entry{
		ID: "pf-b", Facet: entry.Persona, Grain: entry.Action, Type: "role",
		Text: "User holds placeholder role A", Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "Beta"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/pf2", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", Quote: "I hold placeholder role A"}},
	}
	if dPF := DecideApplicabilityMerge(pfA, pfB, ApplicabilityMergeOptions{}); !dPF.Merge {
		t.Fatalf("PersonFact must be exempt from unresolved-name check, got %+v", dPF)
	}

	// 4. Exhaustive 6-scene property test across all 11 table rows + unresolved pairs,
	//  checked under BOTH KnownProjects=nil AND KnownProjects=["Alpha","WS1","WS2"].
	unlimited := mkEntry("p-unl", entry.SelfReport,
		[]entry.Scope{{Kind: entry.ScopeGlobal}}, false,
		[]entry.Evidence{{Source: entry.SrcAbout, Ref: "about/self", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement}},
	)
	limW1 := mkEntry("p-lim-ws1", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeProject, Name: "WS1"}}, false,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/lws1", Day: "2026-12-01", Space: "work", Workspace: "WS1", Who: entry.WhoSelf, Role: "user"}},
	)
	limW2 := mkEntry("p-lim-ws2", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeProject, Name: "WS2"}}, false,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/lws2", Day: "2026-12-02", Space: "work", Workspace: "WS2", Who: entry.WhoSelf, Role: "user"}},
	)
	unstW1 := mkEntry("p-unst-ws1", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeGlobal}}, true,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/uws1", Day: "2026-12-01", Space: "work", Workspace: "WS1", Who: entry.WhoSelf, Role: "user"}},
	)
	unstW2 := mkEntry("p-unst-ws2", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeGlobal}}, true,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/uws2", Day: "2026-12-02", Space: "work", Workspace: "WS2", Who: entry.WhoSelf, Role: "user"}},
	)
	unstMain := mkEntry("p-unst-main", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeGlobal}}, true,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/um1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman}},
	)
	unstNone := mkEntry("p-unst-none", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeGlobal}}, true,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/un1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user"}},
	)
	alphaUnresW1 := mkEntry("unres-alpha-ws1", entry.Behavior,
		[]entry.Scope{{Kind: entry.ScopeProject, Name: "Alpha"}}, false,
		[]entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/aws1", Day: "2026-12-02", Space: "work", Workspace: "WS1", Who: entry.WhoSelf, Role: "user"}},
	)

	scenes := []struct {
		name   string
		place  settle.Place
		isMain bool
	}{
		{"main_dialogue", settle.Place{System: settle.SystemPersona}, true},
		{"WS1", settle.Place{System: settle.SystemPersona, Space: "work", Project: "WS1"}, false},
		{"WS2", settle.Place{System: settle.SystemPersona, Space: "work", Project: "WS2"}, false},
		{"Alpha", settle.Place{System: settle.SystemPersona, Space: "work", Project: "Alpha"}, false},
		{"sibling_workspace", settle.Place{System: settle.SystemPersona, Space: "work", Project: "WS3"}, false},
		{"other_system", settle.Place{System: "feishu", Space: "work", Project: "WS1"}, false},
	}
	// matchRank orders visibility strength: hidden(0) < shown+citation(1) < shown-no-citation(2).
	matchRank := func(m settle.MatchResult) int {
		if !m.Shown {
			return 0
		}
		if m.Cite {
			return 1
		}
		return 2
	}

	pairs := []struct {
		name string
		a, b *entry.Entry
	}{
		{"row1_unl_unl", unlimited, unlimited},
		{"row2_unl_lim", unlimited, limW1},
		{"row3_unl_unst", unlimited, unstW1},
		{"row4_lim_lim", limW1, limW2},
		{"row5_lim_unst_place", limW1, unstW2},
		{"row6_lim_unst_main", limW1, unstMain},
		{"row7_lim_unst_none", limW1, unstNone},
		{"row8_unst_place_pair", unstW1, unstW2},
		{"row9_unst_place_main", unstW1, unstMain},
		{"row10_unst_with_none", unstW1, unstNone},
		{"row11_unst_main_pair", unstMain, unstMain},
		{"same_sys_unresolved_alpha_pair", alphaUnresMain, alphaUnresW1},
		{"diff_sys_unresolved_alpha_pair", alphaUnresMain, alphaSys2},
		{"unresolved_alpha_and_default_w", alphaUnresMain, defInW},
	}

	catalogs := [][]string{nil, {"Alpha", "WS1", "WS2"}}
	for _, p := range pairs {
		dec := DecideApplicabilityMerge(p.a, p.b, ApplicabilityMergeOptions{})
		if !dec.Merge {
			continue
		}
		for _, known := range catalogs {
			appA := settle.ComputeApplicability(settle.ApplicabilityFromEntry(p.a, EntryLegacyDefaultGlobal(p.a), nil, known))
			appB := settle.ComputeApplicability(settle.ApplicabilityFromEntry(p.b, EntryLegacyDefaultGlobal(p.b), nil, known))
			appM := settle.ComputeApplicability(settle.ApplicabilityFromEntry(dec.Candidate, dec.CandidateLegacyDefaultGlobal, nil, known))
			for _, sc := range scenes {
				facts := settle.SessionFacts{Place: sc.place, MainConversation: sc.isMain, Now: "2026-12-06"}
				rA := matchRank(settle.Match(appA, facts))
				rB := matchRank(settle.Match(appB, facts))
				rM := matchRank(settle.Match(appM, facts))
				want := max(rA, rB)
				if rM != want {
					t.Fatalf("pair=%s known=%v scene=%s: merged rank=%d, want wider(%d,%d)=%d",
						p.name, known, sc.name, rM, rA, rB, want)
				}
			}
		}
	}
}

// TestEvidenceDedupAndClassMergeNoMemberCopy verifies evidence dedup preference
// (preserving Quote and direct-user Authority) and that Class Merge never copies
// member evidence onto the parent class.
func TestEvidenceDedupAndClassMergeNoMemberCopy(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")

	// 1. evidenceDedupKey / evidenceBetter preserves Quote & direct-user Authority.
	bare := entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/q1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user"}
	quoted := entry.Evidence{Source: entry.SrcAssistant, Ref: "chats/q1", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Keep rollback notes", Authority: entry.AuthDirectSelfStatement}
	merged := mergeEvidenceDedupSorted([]entry.Evidence{bare}, []entry.Evidence{quoted})
	if !slices.ContainsFunc(merged, func(ev entry.Evidence) bool {
		return ev.Quote == "Keep rollback notes" && ev.Authority == entry.AuthDirectSelfStatement
	}) {
		t.Fatalf("mergeEvidenceDedupSorted dropped quoted/direct-authority row: %+v", merged)
	}

	// 2. Class Merge must NOT copy member evidence onto parent into.Evidence.
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
	c.St.S.Entries["act-1"] = &entry.Entry{
		ID: "act-1", Facet: entry.Interaction, Grain: entry.Action, Parent: "cls-1",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
	}
	c.St.S.Entries["act-2"] = &entry.Entry{
		ID: "act-2", Facet: entry.Interaction, Grain: entry.Action, Parent: "cls-2",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a2", Day: "2026-11-12", Workspace: "ProjectBeta", Who: entry.WhoSelf, Role: "user"}},
	}
	c.St.S.Entries["cls-1"] = &entry.Entry{
		ID: "cls-1", Facet: entry.Interaction, Grain: entry.Class, Type: "diff",
		Text: "Show diff summary", Members: []string{"act-1"}, Status: entry.Stable, Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
	}
	c.St.S.Entries["cls-2"] = &entry.Entry{
		ID: "cls-2", Facet: entry.Interaction, Grain: entry.Class, Type: "diff",
		Text: "Present diff summary", Members: []string{"act-2"}, Status: entry.Stable, Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
	}
	if err := c.Merge("cls-2", "cls-1", "same-system limited class merge", "r1"); err != nil {
		t.Fatalf("class Merge: %v", err)
	}
	if len(c.St.S.Entries["cls-1"].Evidence) != 0 {
		t.Fatalf("class Merge copied member evidence onto parent cls-1: %+v", c.St.S.Entries["cls-1"].Evidence)
	}
}

// TestShadowDecisionTelemetryWithoutSiblings verifies that shadow mode (and
// ENKEEP_APPLICABILITY_MERGE=on) never creates -ap<N> siblings or applies:*
// flags, while recording cell, keep-separate reason, reach bucket, scope/leverage
// diff, and same-text signature upper bound in applicability-merge-shadow-curate.jsonl.
func TestShadowDecisionTelemetryWithoutSiblings(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	for _, tc := range []struct {
		name string
		cfg  string
		env  string
	}{
		{"shadow_cfg", ApplicabilityMergeShadow, ""},
		{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(ApplicabilityMergeEnv, tc.env)
			cs, _ := newCurator(t, nil, "shadow")
			cs.Cfg.Language = "en"
			cs.Cfg.ApplicabilityMerge = tc.cfg
			cs.Now = func() time.Time { return fixedNow }

			sid1 := cs.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: "Shadow sibling probe",
				Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Leverage: &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonWeeks},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/ss1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
			}, "r1")
			sid2 := cs.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: "Shadow sibling probe",
				Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				Leverage: &entry.Leverage{Reach: entry.ReachEveryTurn, Horizon: entry.HorizonLasting},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/ss2", Day: "2026-11-12", Workspace: "ProjectBeta", Who: entry.WhoSelf, Role: "user"}},
			}, "r2")
			if sid1 != sid2 || len(cs.St.S.Entries) != 1 {
				t.Fatalf("must not create -ap1 sibling: sid1=%q sid2=%q entries=%d", sid1, sid2, len(cs.St.S.Entries))
			}
			for _, f := range cs.St.S.Entries[sid1].Flags {
				if strings.HasPrefix(f, "applies:") {
					t.Fatalf("must not write applies:* flags: %v", cs.St.S.Entries[sid1].Flags)
				}
			}
			run := &store.Run{ID: "r2", Counts: map[string]int{}}
			cs.FlushShadowRun(run)
			if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("expected run.Counts[shadow_decision_panic]=0, got %+v", run.Counts)
			}
			snaps := readJSONLLines[CurateShadowSnapshot](t, filepath.Join(cs.St.Dir, ApplicabilityMergeShadowFile))
			if len(snaps) != 2 || snaps[0].Kind != "merge_diff" || snaps[1].Kind != "run_summary" {
				t.Fatalf("expected [merge_diff, run_summary], got %+v", snaps)
			}
			sum := snaps[1]
			if sum.ShadowDecisionsTotal != 1 || sum.ShadowDecisionsDiff != 1 ||
				sum.ShadowDetailLinesWritten != 1 || sum.ShadowDetailLinesDropped != 0 ||
				sum.ShadowDecisionPanics == nil || *sum.ShadowDecisionPanics != 0 ||
				sum.MergeCellCounts[string(MergeCellRow5LimitedUnstatedPlace)] != 1 ||
				sum.KeepSeparateReasonCounts[string(KeepSeparateLimitedUnstated)] != 1 ||
				sum.ReachCompareCounts["binding_diff"] != 1 ||
				sum.ScopeMergeDiffs != 1 ||
				sum.LeverageMergeDiffs != 1 ||
				sum.SameTextGroupSigUpperBound[SameTextGroupID(sid1)] < 2 ||
				sum.SameTextGroupSigUpperBoundHistogram["2"] != 1 {
				t.Fatalf("unexpected shadow run_summary telemetry: %+v", sum)
			}
		})
	}
}

// TestShadowPanicRecoveryCoversRecordingAndReportsRunCounts verifies that panics
// inside the shadow recording path (EntryDecisionSignature / state access /
// sidecar write) are caught by the same recovery boundary as decision evaluation,
// never interrupt Observe or Merge, and surface in both run.Counts["shadow_decision_panic"]
// and the per-run shadow summary JSONL line.
func TestShadowPanicRecoveryCoversRecordingAndReportsRunCounts(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	beforeGlobal := ShadowDecisionPanicCount()
	prevHook := shadowRecordHookForTest
	shadowRecordHookForTest = func() {
		panic("injected shadow recording panic")
	}
	t.Cleanup(func() { shadowRecordHookForTest = prevHook })

	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
	c.Now = func() time.Time { return fixedNow }

	// 1. Observe repeated sighting triggers shadow recording panic -> Observe still succeeds.
	idA := c.Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Always attach rollback notes",
		Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
	}, "run-panic")
	idA2 := c.Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Always attach rollback notes",
		Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p2", Day: "2026-11-12", Who: entry.WhoSelf, Role: "user"}},
	}, "run-panic")
	if idA != idA2 || c.St.S.Entries[idA].Count != 2 {
		t.Fatalf("Observe interrupted by shadow recording panic: idA=%q idA2=%q count=%d", idA, idA2, c.St.S.Entries[idA].Count)
	}

	// 2. Merge triggers shadow recording panic -> Merge still succeeds cleanly.
	idB := c.Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Include rollback notes",
		Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p3", Day: "2026-11-14", Workspace: "ProjectBeta", Who: entry.WhoSelf, Role: "user"}},
	}, "run-panic")
	if err := c.Merge(idB, idA, "merge despite shadow panic", "run-panic"); err != nil {
		t.Fatalf("Merge interrupted by shadow recording panic: %v", err)
	}

	// Disable hook before flushing so summary line writes cleanly and reports both panics.
	shadowRecordHookForTest = nil
	run := &store.Run{ID: "run-panic", Counts: map[string]int{}}
	c.settleAll("2026-12-06", run)

	if run.Counts["shadow_decision_panic"] != 2 {
		t.Fatalf("run.Counts[shadow_decision_panic] = %d, want 2", run.Counts["shadow_decision_panic"])
	}
	if got := ShadowDecisionPanicCount(); got != beforeGlobal+2 {
		t.Fatalf("ShadowDecisionPanicCount = %d, want %d", got, beforeGlobal+2)
	}
	snaps := readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
	if len(snaps) == 0 {
		t.Fatal("expected run_summary snapshot reporting shadow panics")
	}
	last := snaps[len(snaps)-1]
	if last.Kind != "run_summary" || last.ShadowDecisionPanics == nil || *last.ShadowDecisionPanics != 2 {
		t.Fatalf("expected run_summary with shadow_decision_panic=2, got %+v", last)
	}

	// 3. Cloning panic before Observe/Merge mutation is also recovered inside the
	//    shadow boundary without interrupting legacy mutations.
	beforeCloneGlobal := ShadowDecisionPanicCount()
	prevCloneHook := shadowCloneHookForTest
	shadowCloneHookForTest = func() {
		panic("injected shadow clone panic")
	}
	t.Cleanup(func() { shadowCloneHookForTest = prevCloneHook })

	idC := c.Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Keep clone panics isolated",
		Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cp1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
	}, "run-clone-panic")
	idC2 := c.Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Keep clone panics isolated",
		Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cp2", Day: "2026-11-12", Who: entry.WhoSelf, Role: "user"}},
	}, "run-clone-panic")
	if idC != idC2 || c.St.S.Entries[idC].Count != 2 {
		t.Fatalf("Observe interrupted by shadow clone panic: idC=%q idC2=%q count=%d", idC, idC2, c.St.S.Entries[idC].Count)
	}
	shadowCloneHookForTest = nil
	cloneRun := &store.Run{ID: "run-clone-panic", Counts: map[string]int{}}
	c.FlushShadowRun(cloneRun)
	if cloneRun.Counts["shadow_decision_panic"] != 1 || ShadowDecisionPanicCount() != beforeCloneGlobal+1 {
		t.Fatalf("expected clone panic count=1 (global=%d->%d), got run.Counts=%+v", beforeCloneGlobal, ShadowDecisionPanicCount(), cloneRun.Counts)
	}

	// 4. Evicting an un-flushed collector past maxShadowActiveRunCollectors flushes
	//    its run_summary with its panic count and increments ShadowEvictedPanicCount
	//    without double-counting ShadowDecisionPanicCount.
	activeShadowRunMu.Lock()
	clear(activeShadowRuns)
	activeShadowRunMu.Unlock()
	beforeEvictGlobal := ShadowDecisionPanicCount()
	beforeEvictCounter := ShadowEvictedPanicCount()
	var curators []*Curator
	for i := 0; i <= maxShadowActiveRunCollectors; i++ {
		ci, _ := newCurator(t, nil, "shadow")
		ci.Cfg.Language = "en"
		ci.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
		ci.Now = func() time.Time { return fixedNow }
		curators = append(curators, ci)
		t.Cleanup(func() { ci.FlushShadowRun(&store.Run{ID: "cleanup"}) })
	}
	// Inject 1 panic on the oldest un-flushed curator (curators[0]).
	shadowRecordHookForTest = func() { panic("evicted collector panic") }
	curators[0].Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Eviction panic rule",
		Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/ev0a", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
	}, "run-evict-0")
	curators[0].Observe(&entry.Entry{
		Facet: entry.Interaction, Grain: entry.Action, Text: "Eviction panic rule",
		Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/ev0b", Day: "2026-11-11", Who: entry.WhoSelf, Role: "user"}},
	}, "run-evict-0")
	shadowRecordHookForTest = nil
	// Trigger normal shadow merges on curators[1..maxShadowActiveRunCollectors] to evict curators[0].
	for i := 1; i <= maxShadowActiveRunCollectors; i++ {
		rid := fmt.Sprintf("run-evict-%d", i)
		txt := fmt.Sprintf("Eviction filler rule %d", i)
		curators[i].Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: txt,
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/ev%da", i), Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
		}, rid)
		curators[i].Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: txt,
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/ev%db", i), Day: "2026-11-11", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
		}, rid)
	}
	if ShadowEvictedPanicCount() != beforeEvictCounter+1 {
		t.Fatalf("ShadowEvictedPanicCount = %d, want %d", ShadowEvictedPanicCount(), beforeEvictCounter+1)
	}
	if ShadowDecisionPanicCount() != beforeEvictGlobal+1 {
		t.Fatalf("ShadowDecisionPanicCount must not double-count on eviction: got %d, want %d", ShadowDecisionPanicCount(), beforeEvictGlobal+1)
	}
	evictSnaps := readJSONLLines[CurateShadowSnapshot](t, filepath.Join(curators[0].St.Dir, ApplicabilityMergeShadowFile))
	if len(evictSnaps) == 0 || evictSnaps[len(evictSnaps)-1].Kind != "run_summary" ||
		evictSnaps[len(evictSnaps)-1].ShadowDecisionPanics == nil || *evictSnaps[len(evictSnaps)-1].ShadowDecisionPanics != 1 {
		t.Fatalf("evicted oldest collector must flush run_summary with shadow_decision_panic=1, got %+v", evictSnaps)
	}
}

// TestShadowBoundedMemoryAndDiskDetailCap verifies per-run collector bounds:
//   - identical legacy==new merges emit zero merge_diff detail lines;
//   - differing merges cap merge_diff detail lines at maxShadowDetailLinesPerRun (64)
//     and record overflow in shadow_detail_lines_dropped;
//   - one run_summary line emits histogram computed once at run end;
//   - flushing releases the per-run collector from activeShadowRuns.
func TestShadowBoundedMemoryAndDiskDetailCap(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
	c.Now = func() time.Time { return fixedNow }

	// 10 identical merges (same ProjectAlpha limited scope, no diff -> 0 detail lines).
	for i := 0; i < 10; i++ {
		txt := fmt.Sprintf("Identical merge rule %02d", i)
		c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: txt,
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/id-a-%d", i), Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
		}, "run-cap")
		c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: txt,
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/id-b-%d", i), Day: "2026-11-11", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
		}, "run-cap")
	}

	// 100 differing merges (limited ProjectAlpha + defaulted global -> exceeds 64 detail cap).
	for i := 0; i < 100; i++ {
		txt := fmt.Sprintf("Differing merge rule %03d", i)
		c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: txt,
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/df-a-%d", i), Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
		}, "run-cap")
		c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: txt,
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/df-b-%d", i), Day: "2026-11-11", Workspace: "ProjectBeta", Who: entry.WhoSelf, Role: "user"}},
		}, "run-cap")
	}

	run := &store.Run{ID: "run-cap", Counts: map[string]int{}}
	c.FlushShadowRun(run)

	// Per-run collector for c must be released immediately after flush.
	if col := c.takeShadowRunCollector(); col != nil {
		t.Fatalf("expected per-run collector to be released after FlushShadowRun, still held %+v", col)
	}
	if run.Counts["shadow_decision_panic"] != 0 {
		t.Fatalf("expected shadow_decision_panic=0, got %d", run.Counts["shadow_decision_panic"])
	}

	snaps := readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
	detailCount := 0
	var summary *CurateShadowSnapshot
	for i := range snaps {
		switch snaps[i].Kind {
		case "merge_diff":
			detailCount++
		case "run_summary":
			summary = &snaps[i]
		}
	}
	if detailCount != maxShadowDetailLinesPerRun {
		t.Fatalf("merge_diff detail lines = %d, want cap %d", detailCount, maxShadowDetailLinesPerRun)
	}
	if summary == nil {
		t.Fatal("missing run_summary line")
	}
	if summary.ShadowDecisionsTotal != 110 ||
		summary.ShadowDecisionsDiff != 100 ||
		summary.ShadowDetailLinesWritten != maxShadowDetailLinesPerRun ||
		summary.ShadowDetailLinesDropped != 100-maxShadowDetailLinesPerRun ||
		summary.ShadowDecisionPanics == nil || *summary.ShadowDecisionPanics != 0 ||
		summary.SameTextGroupSigUpperBoundHistogram["1"] != 10 ||
		summary.SameTextGroupSigUpperBoundHistogram["2"] != 100 {
		t.Fatalf("unexpected bounded summary: %+v", *summary)
	}
	if len(summary.SameTextGroupSigUpperBound) > maxShadowDiffSamples {
		t.Fatalf("SameTextGroupSigUpperBound len = %d exceeds sample cap %d", len(summary.SameTextGroupSigUpperBound), maxShadowDiffSamples)
	}
	if summary.FlushSeq != 1 {
		t.Fatalf("single-flush run_summary FlushSeq = %d, want 1", summary.FlushSeq)
	}

	// Multi-flush within the SAME run_id: flushing twice (40 differing merges +
	// FlushShadowRun + 40 differing merges + FlushShadowRun) MUST keep total
	// merge_diff detail lines across the whole run <= maxShadowDetailLinesPerRun (64)
	// and tag each run_summary with incrementing flush_seq (1, 2).
	c2, _ := newCurator(t, nil, "shadow")
	c2.Cfg.Language = "en"
	c2.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
	c2.Now = func() time.Time { return fixedNow }
	emitDiffBatch := func(prefix string, count int) {
		for i := 0; i < count; i++ {
			txt := fmt.Sprintf("Multi-flush rule %s-%03d", prefix, i)
			c2.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: txt,
				Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/mf-%s-a-%d", prefix, i), Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
			}, "run-multi-flush")
			c2.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: txt,
				Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/mf-%s-b-%d", prefix, i), Day: "2026-11-11", Workspace: "ProjectBeta", Who: entry.WhoSelf, Role: "user"}},
			}, "run-multi-flush")
		}
	}
	mfRun := &store.Run{ID: "run-multi-flush", Counts: map[string]int{}}
	emitDiffBatch("w1", 40)
	c2.FlushShadowRun(mfRun)
	emitDiffBatch("w2", 40)
	c2.FlushShadowRun(mfRun)

	mfSnaps := readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c2.St.Dir, ApplicabilityMergeShadowFile))
	mfDetailCount := 0
	var mfSummaries []CurateShadowSnapshot
	for _, sn := range mfSnaps {
		switch sn.Kind {
		case "merge_diff":
			mfDetailCount++
		case "run_summary":
			mfSummaries = append(mfSummaries, sn)
		}
	}
	if mfDetailCount != maxShadowDetailLinesPerRun {
		t.Fatalf("multi-flush same run_id merge_diff lines = %d, want per-run cap %d", mfDetailCount, maxShadowDetailLinesPerRun)
	}
	if len(mfSummaries) != 2 {
		t.Fatalf("multi-flush run_summary count = %d, want 2", len(mfSummaries))
	}
	if mfSummaries[0].FlushSeq != 1 || mfSummaries[1].FlushSeq != 2 {
		t.Fatalf("multi-flush FlushSeq = [%d, %d], want [1, 2]", mfSummaries[0].FlushSeq, mfSummaries[1].FlushSeq)
	}
	sumDecisions := mfSummaries[0].ShadowDecisionsTotal + mfSummaries[1].ShadowDecisionsTotal
	sumWritten := mfSummaries[0].ShadowDetailLinesWritten + mfSummaries[1].ShadowDetailLinesWritten
	sumDropped := mfSummaries[0].ShadowDetailLinesDropped + mfSummaries[1].ShadowDetailLinesDropped
	if sumDecisions != 80 || sumWritten != maxShadowDetailLinesPerRun || sumDropped != 80-maxShadowDetailLinesPerRun {
		t.Fatalf("multi-flush summary sums = (decisions=%d, written=%d, dropped=%d), want (80, %d, %d)",
			sumDecisions, sumWritten, sumDropped, maxShadowDetailLinesPerRun, 80-maxShadowDetailLinesPerRun)
	}
}

// TestSettleScopedStableFallbackAndExpiryGap verifies scoped settle status transitions:
//   - removing supporting evidence or detaching members drops Stable -> Candidate under direct on mode;
//   - after valid-time expiry -> Retired: a different-Text new entry takes effect cleanly, while
//     same-Text reactivation with a later end date is dropped by Observe (documented follow-up gap).
func TestSettleScopedStableFallbackAndExpiryGap(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	// 1. Stable behavioral entry falls back to Candidate when evidence is forgotten.
	c, _ := newCurator(t, nil, "shadow")
	c.Cfg.Language = "en"
	c.Cfg.ApplicabilityMerge = ApplicabilityMergeOn
	c.Now = func() time.Time { return fixedNow }
	c.St.S.ActiveDays = []string{"2026-11-10", "2026-11-12", "2026-12-06"}

	c.St.S.Entries["cls-fb"] = &entry.Entry{
		ID: "cls-fb", Facet: entry.Interaction, Grain: entry.Class, Type: "style",
		Text: "Keep logs brief", Status: entry.Stable, Origin: entry.Behavior,
		Members: []string{"act-fb1", "act-fb2"}, First: "2026-11-10", Last: "2026-11-12", Count: 2,
	}
	c.St.S.Entries["act-fb1"] = &entry.Entry{
		ID: "act-fb1", Facet: entry.Interaction, Grain: entry.Action, Parent: "cls-fb",
		Text: "Keep logs brief 1", Status: entry.Candidate, Origin: entry.Behavior,
		First: "2026-11-10", Last: "2026-11-10", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/fb1", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user"}},
	}
	c.St.S.Entries["act-fb2"] = &entry.Entry{
		ID: "act-fb2", Facet: entry.Interaction, Grain: entry.Action, Parent: "cls-fb",
		Text: "Keep logs brief 2", Status: entry.Candidate, Origin: entry.Behavior,
		First: "2026-11-12", Last: "2026-11-12", Count: 1,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/fb2", Day: "2026-11-12", Who: entry.WhoSelf, Role: "user"}},
	}
	// Forget chats/fb2 -> cls-fb drops to 1 day / 1 occurrence -> MUST drop Stable -> Candidate!
	c.forgetEntries(func(ref string) bool { return ref == "chats/fb2" })
	c.settleAll("2026-12-06", &store.Run{ID: "r-fb", Counts: map[string]int{}})
	if got := c.St.S.Entries["cls-fb"].Status; got != entry.Candidate {
		t.Fatalf("stable class after forgetting member evidence stayed %q, want candidate", got)
	}

	// 2. Valid-time expiry -> Retired: different-Text new entry succeeds; same-Text sighting is dropped (known gap).
	idExp := c.Observe(&entry.Entry{
		Facet: entry.Workflow, Grain: entry.Action, Text: "Freeze schema migrations",
		Origin: entry.SelfReport, First: "2026-11-01", Last: "2026-11-01",
		Vt:       &entry.ValidTime{F: "2026-11-01", T: "2026-12-01", P: entry.VTPrecDay, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/exp1", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user"}},
	}, "r-exp1")
	c.settleAll("2026-12-06", &store.Run{ID: "r-exp2", Counts: map[string]int{}})
	if c.St.S.Entries[idExp].Status != entry.Retired {
		t.Fatalf("expired entry status = %q, want retired", c.St.S.Entries[idExp].Status)
	}

	// Different text with extended end date takes effect cleanly.
	idExtNew := c.Observe(&entry.Entry{
		Facet: entry.Workflow, Grain: entry.Action, Text: "Freeze schema migrations through December 31",
		Origin: entry.SelfReport, First: "2026-12-06", Last: "2026-12-06",
		Vt:       &entry.ValidTime{F: "2026-12-06", T: "2026-12-31", P: entry.VTPrecDay, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/exp2", Day: "2026-12-06", Who: entry.WhoSelf, Role: "user"}},
	}, "r-exp3")
	c.settleAll("2026-12-06", &store.Run{ID: "r-exp4", Counts: map[string]int{}})
	if c.St.S.Entries[idExtNew] == nil || c.St.S.Entries[idExtNew].Status != entry.Stable {
		t.Fatalf("different-text extended entry should become Stable, got %+v", c.St.S.Entries[idExtNew])
	}

	// Documented follow-up gap: exact same Text with later end date hits Retired in Observe and returns "".
	idSameDrop := c.Observe(&entry.Entry{
		Facet: entry.Workflow, Grain: entry.Action, Text: "Freeze schema migrations",
		Origin: entry.SelfReport, First: "2026-12-06", Last: "2026-12-06",
		Vt:       &entry.ValidTime{F: "2026-12-06", T: "2026-12-31", P: entry.VTPrecDay, B: entry.VTBasisStated},
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/exp3", Day: "2026-12-06", Who: entry.WhoSelf, Role: "user"}},
	}, "r-exp5")
	if idSameDrop != "" {
		t.Fatalf("expected documented expiry gap (same-Text post-Retired Observe drop), got %q", idSameDrop)
	}
}

// TestCurateScopedRecountSidecarScrubAndCitations verifies recountWithMode,
// sidecar forget scrubbing, text-only weekly suggestion, and depth-2 citations.
func TestCurateScopedRecountSidecarScrubAndCitations(t *testing.T) {
	t.Setenv(ApplicabilityMergeEnv, "")
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	// 1. recount always uses legacy off accumulation (safe for ReplayEvents),
	//    while recountWithMode(..., ApplicabilityMergeOn) uses scoped accumulation.
	{
		st := &store.State{Entries: map[string]*entry.Entry{
			"m1": {
				ID: "m1", Facet: entry.Interaction, Grain: entry.Action,
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/s4a", Day: "2026-11-10", Workspace: "ProjectAlpha"}},
			},
			"m2": {
				ID: "m2", Facet: entry.Interaction, Grain: entry.Action, OriginVersion: "daily/21@rules/5",
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/s4b", Day: "2026-11-12"}},
			},
		}}
		clsOn := &entry.Entry{ID: "cls-on", Facet: entry.Interaction, Grain: entry.Class, Members: []string{"m1", "m2"}}
		st.Entries[clsOn.ID] = clsOn
		recountWithMode(st, clsOn, ApplicabilityMergeOn)
		if hasGlobalScope(clsOn.Scopes) {
			t.Fatalf("recountWithMode(on) widened class to global: %+v", clsOn.Scopes)
		}
		clsLegacy := &entry.Entry{ID: "cls-legacy", Facet: entry.Interaction, Grain: entry.Class, Members: []string{"m1", "m2"}}
		st.Entries[clsLegacy.ID] = clsLegacy
		recount(st, clsLegacy)
		if !hasGlobalScope(clsLegacy.Scopes) {
			t.Fatalf("recount(legacy) should preserve legacy union, got %+v", clsLegacy.Scopes)
		}
	}

	// 2. ForgetSources scrubs periodic-evidence.jsonl and periodic-suggestions.jsonl;
	//    provenance is capped at 20 with provenance_total.
	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Cfg.ApplicabilityMerge = ApplicabilityMergeShadow
		c.Now = func() time.Time { return fixedNow }

		id := c.Observe(&entry.Entry{
			Facet: entry.Interaction, Grain: entry.Action, Text: "Verify state everywhere",
			Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
			Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
			Evidence: []entry.Evidence{
				{Source: entry.SrcAssistant, Ref: "chats/keep-1", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user"},
				{Source: entry.SrcAssistant, Ref: "chats/drop-1", Day: "2026-11-12", Who: entry.WhoSelf, Role: "user"},
			},
		}, "r1")
		var manyCites []PeriodicCitation
		for i := 0; i < 25; i++ {
			manyCites = append(manyCites, PeriodicCitation{EntryID: id, Source: entry.SrcAssistant, Ref: fmt.Sprintf("chats/keep-%d", i+1), Day: "2026-11-10"})
		}
		evCap := PeriodicEvidenceRecord{ID: "pev-cap", TargetID: id, TargetKind: "entry", SourceTier: SourceTierPeriodic, Pass: "curate_weekly", Period: "2026-W49", Day: "2026-12-06", Action: "cap_test", Summary: "cap test"}
		c.recordPeriodicSidecars(&evCap, nil, manyCites, []string{id})

		evDrop := PeriodicEvidenceRecord{ID: "pev-drop", TargetID: "target-other", TargetKind: "entry", SourceTier: SourceTierPeriodic, Pass: "curate_weekly", Period: "2026-W49", Day: "2026-12-06", Action: "drop_test", Summary: "drop test"}
		sugDrop := PeriodicSuggestionRecord{ID: "psg-drop", TargetID: "target-other", TargetKind: "entry", SourceTier: SourceTierPeriodic, Pass: "curate_weekly", Period: "2026-W49", Day: "2026-12-06", Action: "drop_test"}
		c.recordPeriodicSidecars(&evDrop, &sugDrop, []PeriodicCitation{{EntryID: "e-x", Source: entry.SrcAssistant, Ref: "chats/drop-1", Day: "2026-11-12"}}, []string{"target-other"})

		evsBefore := readJSONLLines[PeriodicEvidenceRecord](t, filepath.Join(c.St.Dir, PeriodicEvidenceFile))
		if len(evsBefore) != 2 || len(evsBefore[0].Provenance) != maxPeriodicProvenance || evsBefore[0].ProvenanceTotal != 25 {
			t.Fatalf("expected 20-capped provenance + total=25, got %+v", evsBefore)
		}

		if _, _, err := c.forgetWithStatus(func(ref string) bool { return ref == "chats/drop-1" }); err != nil {
			t.Fatalf("forgetWithStatus: %v", err)
		}
		evsAfter := readJSONLLines[PeriodicEvidenceRecord](t, filepath.Join(c.St.Dir, PeriodicEvidenceFile))
		sugsAfter := readJSONLLines[PeriodicSuggestionRecord](t, filepath.Join(c.St.Dir, PeriodicSuggestionsFile))
		if len(evsAfter) != 1 || evsAfter[0].ID != "pev-cap" || len(sugsAfter) != 0 {
			t.Fatalf("forgotten sidecar records not scrubbed: evs=%+v sugs=%+v", evsAfter, sugsAfter)
		}
	}

	// 3. applyMerges under direct on mode emits suggestion when ONLY k.Text changes.
	{
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		c.Cfg.ApplicabilityMerge = ApplicabilityMergeOn
		c.Now = func() time.Time { return fixedNow }
		k := &entry.Entry{
			ID: "cls-reword", Facet: entry.Interaction, Grain: entry.Class, Type: "style",
			Text: "Old class wording", Situation: "Same situation", Status: entry.Stable, Origin: entry.Behavior,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/rw1", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user"}},
		}
		c.St.S.Entries[k.ID] = k
		run := &store.Run{ID: "w-s11", Period: "2026-W49", Counts: map[string]int{}}
		c.applyMerges(map[string]*entry.Entry{"k1": k}, []mergeKind{{
			Classes:   []string{"k1"},
			Situation: "Same situation",
			Text:      "Improved class wording",
			Reason:    "clearer phrasing",
		}}, "2026-12-06", run)
		if run.Counts["periodic_merge_suggestions"] != 1 {
			t.Fatalf("text-only merge change did not emit periodic suggestion: %+v", run.Counts)
		}
		if c.St.S.Entries[k.ID].Text != "Old class wording" {
			t.Fatalf("applicability-merge on mode mutated class text in place: %q", c.St.S.Entries[k.ID].Text)
		}
	}

	// 4. collectEntryCitations walks Abstract -> Class -> Action (depth 2).
	{
		st := &store.State{Entries: map[string]*entry.Entry{
			"act-d2": {
				ID: "act-d2", Facet: entry.Judgement, Grain: entry.Action,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/d2", Day: "2026-11-10", Workspace: "ProjectAlpha"}},
			},
			"cls-d1": {
				ID: "cls-d1", Facet: entry.Judgement, Grain: entry.Class,
				Members: []string{"act-d2"},
			},
			"abs-d0": {
				ID: "abs-d0", Facet: entry.Judgement, Grain: entry.Abstract,
				Members: []string{"cls-d1"},
			},
		}}
		cites := collectEntryCitations(st, st.Entries["abs-d0"])
		if len(cites) != 1 || cites[0].Ref != "chats/d2" {
			t.Fatalf("collectEntryCitations did not reach action depth: %+v", cites)
		}
	}
}

// TestCurateShadowMatchesOffByteIdentical verifies that applicability_merge=shadow
// and ENKEEP_APPLICABILITY_MERGE=on produce 100% byte-identical state.Entries
// (including Flags, with ZERO exclusions) and 100% byte-identical Events()
// compared to off across every curate path that accepts mode or adds lazy
// shadow calculation (Observe, Merge, consolidate/settleSubset, weekly merge/abstract/
// impact, cards, streaming_daily cold tier, forget, and seeds), while proving
// that shadow actually executed and emitted non-empty summaries with 0 panics.
func TestCurateShadowMatchesOffByteIdentical(t *testing.T) {
	fixedNow := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	assertParity := func(t *testing.T, label string, offEntries, offEvents, gotEntries, gotEvents []byte) {
		t.Helper()
		if !bytes.Equal(offEntries, gotEntries) {
			t.Fatalf("%s Entries diverged from off (zero exclusions):\noff: %s\ngot: %s", label, string(offEntries), string(gotEntries))
		}
		if !bytes.Equal(offEvents, gotEvents) {
			t.Fatalf("%s Events diverged from off (zero exclusions):\noff: %s\ngot: %s", label, string(offEvents), string(gotEvents))
		}
	}

	marshalStateAndEvents := func(t *testing.T, c *Curator) (entriesJSON, eventsJSON []byte) {
		t.Helper()
		rawEntries, err := json.Marshal(c.St.S.Entries)
		if err != nil {
			t.Fatalf("marshal entries: %v", err)
		}
		evs, err := c.St.Events()
		if err != nil {
			t.Fatalf("Events: %v", err)
		}
		rawEvents, err := json.Marshal(evs)
		if err != nil {
			t.Fatalf("marshal events: %v", err)
		}
		return rawEntries, rawEvents
	}

	// 1. Observe + Merge + consolidate (classNeedsRecountWithShadow + settleAll).
	t.Run("observe_merge_consolidate", func(t *testing.T) {
		runPath := func(cfgMode, envMode string) (entriesJSON, eventsJSON []byte, run *store.Run, snaps []CurateShadowSnapshot) {
			t.Setenv(ApplicabilityMergeEnv, envMode)
			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			c.Cfg.ApplicabilityMerge = cfgMode
			c.Now = func() time.Time { return fixedNow }
			c.St.S.ActiveDays = []string{"2026-10-01", "2026-11-10", "2026-11-20", "2026-12-06"}

			const rid = "daily-parity-1"
			idA := c.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: "Attach rollback notes before config edits",
				Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Leverage: &entry.Leverage{Reach: entry.ReachProject, Horizon: entry.HorizonWeeks},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/so1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback notes"}},
			}, rid)
			c.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: "Attach rollback notes before config edits",
				Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				Leverage: &entry.Leverage{Reach: entry.ReachEveryTurn, Horizon: entry.HorizonLasting},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/so2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Attach rollback notes"}},
			}, rid)
			c.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: "Verify state everywhere",
				Origin:   entry.SelfReport,
				Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}},
				Evidence: []entry.Evidence{{Source: entry.SrcAbout, Ref: "about/self", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Quote: "Verify state everywhere"}},
			}, rid)
			idC := c.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: "Include rollback instructions for config edits",
				Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/so4", Day: "2026-11-22", Workspace: "ProjectBeta", Who: entry.WhoSelf, Role: "user"}},
			}, rid)
			if err := c.Merge(idC, idA, "merge action pair", rid); err != nil {
				t.Fatalf("Merge: %v", err)
			}
			// Class with mixed concrete + defaulted-global members to trigger classNeedsRecountWithShadow.
			c.St.S.Entries["act-cm1"] = &entry.Entry{
				ID: "act-cm1", Facet: entry.Interaction, Grain: entry.Action, Parent: "cls-mix",
				First: "2026-11-10", Last: "2026-11-10", Count: 1,
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cm1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
			}
			c.St.S.Entries["act-cm2"] = &entry.Entry{
				ID: "act-cm2", Facet: entry.Interaction, Grain: entry.Action, Parent: "cls-mix",
				OriginVersion: "daily/21@rules/5", First: "2026-11-20", Last: "2026-11-20", Count: 1,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/cm2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user"}},
			}
			c.St.S.Entries["cls-mix"] = &entry.Entry{
				ID: "cls-mix", Facet: entry.Interaction, Grain: entry.Class, Type: "diff",
				Text: "Show diff summary", Status: entry.Stable, Origin: entry.Behavior,
				Members: []string{"act-cm1", "act-cm2"}, First: "2026-11-10", Last: "2026-11-20", Count: 1,
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			}
			run = &store.Run{ID: rid, Counts: map[string]int{}}
			c.settleAll("2026-12-06", run)
			entriesJSON, eventsJSON = marshalStateAndEvents(t, c)
			snaps = readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
			return entriesJSON, eventsJSON, run, snaps
		}
		offE, offEv, _, offSnaps := runPath(ApplicabilityMergeOff, "")
		if len(offSnaps) != 0 {
			t.Fatalf("off mode wrote unexpected shadow snapshots: %+v", offSnaps)
		}
		for _, tc := range []struct{ name, cfg, env string }{
			{"shadow", ApplicabilityMergeShadow, ""},
			{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
		} {
			gotE, gotEv, run, snaps := runPath(tc.cfg, tc.env)
			assertParity(t, tc.name, offE, offEv, gotE, gotEv)
			if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("%s: expected run.Counts[shadow_decision_panic]=0, got %+v", tc.name, run.Counts)
			}
			var sum *CurateShadowSnapshot
			for i := range snaps {
				if snaps[i].Kind == "run_summary" {
					sum = &snaps[i]
				}
			}
			if sum == nil || sum.ShadowDecisionsTotal < 2 || sum.ClassScopeDiffs < 1 ||
				sum.ShadowDecisionPanics == nil || *sum.ShadowDecisionPanics != 0 {
				t.Fatalf("%s: shadow must prove execution with summary (decisions>=2, class_diffs>=1, panic=0), got %+v", tc.name, snaps)
			}
		}
	})

	// 2. Weekly passes: runMergeClasses (merge.go), runLiftAbstracts (abstract.go), runReviewImpact (abstract.go).
	t.Run("weekly_merge_abstract_impact", func(t *testing.T) {
		runPath := func(cfgMode, envMode string) (entriesJSON, eventsJSON []byte, run *store.Run, snaps []CurateShadowSnapshot) {
			t.Setenv(ApplicabilityMergeEnv, envMode)
			c, _ := newCurator(t, applicabilityBaselineStubModel{}, "shadow")
			c.Cfg.Language = "en"
			c.Cfg.ApplicabilityMerge = cfgMode
			c.Now = func() time.Time { return fixedNow }
			c.St.S.ActiveDays = []string{"2026-11-10", "2026-11-20", "2026-12-01", "2026-12-06"}
			c.St.S.Entries["cls-m1"] = &entry.Entry{
				ID: "cls-m1", Facet: entry.Interaction, Grain: entry.Class, Type: "merge_check",
				Text: "Check rollback notes before merging in ProjectAlpha", Situation: "Merging in ProjectAlpha",
				Status: entry.Stable, Origin: entry.Behavior, Count: 3, First: "2026-11-10", Last: "2026-12-01",
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/w1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user", Quote: "Check rollback notes"}},
			}
			c.St.S.Entries["cls-m2"] = &entry.Entry{
				ID: "cls-m2", Facet: entry.Interaction, Grain: entry.Class, Type: "merge_check",
				Text: "Confirm rollback notes prior to merge", Situation: "Prior to code merge",
				Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-20", Last: "2026-12-01",
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true, OriginVersion: "daily/21@ruleset",
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/w2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Confirm rollback notes"}},
			}
			for _, e := range []*entry.Entry{
				{
					ID: "cls-a1", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
					Text: "Run a narrow pilot before full rollout", Situation: "Release planning", Choice: "Start with a pilot",
					Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
					ActiveDays: []string{"2026-11-10", "2026-11-20"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
					Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a1", Day: "2026-11-10", Who: entry.WhoSelf, Role: "user", Quote: "Run a narrow pilot first"}},
				},
				{
					ID: "cls-a2", Facet: entry.Judgement, Grain: entry.Class, Type: "release",
					Text: "Verify staging telemetry before wide deployment", Situation: "Release verification", Choice: "Check staging metrics",
					Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-10", Last: "2026-11-20",
					ActiveDays: []string{"2026-11-10", "2026-11-20"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectBeta"}},
					Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a2", Day: "2026-11-20", Who: entry.WhoSelf, Role: "user", Quote: "Check staging metrics first"}},
				},
				{
					ID: "cls-a3", Facet: entry.Judgement, Grain: entry.Class, Type: "config",
					Text: "Stage configuration changes on one node first", Situation: "Config updates", Choice: "Canary one node",
					Status: entry.Stable, Origin: entry.Behavior, Count: 2, First: "2026-11-20", Last: "2026-12-01",
					ActiveDays: []string{"2026-11-20", "2026-12-01"}, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
					Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/a3", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", Quote: "Canary one node first"}},
				},
				{
					ID: "abs-existing", Facet: entry.Judgement, Grain: entry.Abstract,
					Text: "Prefer reversible validation steps before broad rollout", Default: "Apply changes everywhere immediately",
					Situations: []string{"release_planning"}, Status: entry.Stable, Origin: entry.Behavior,
					Members: []string{"cls-a1"}, First: "2026-11-10", Last: "2026-11-20",
					Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				},
			} {
				c.St.S.Entries[e.ID] = e
			}
			run = &store.Run{ID: "weekly-parity", Kind: "weekly", Period: "2026-W49", Counts: map[string]int{}}
			if err := c.runMergeClasses(context.Background(), applicabilityBaselineStubModel{}, "2026-12-06", run, nil, false); err != nil {
				t.Fatalf("runMergeClasses: %v", err)
			}
			if err := c.runLiftAbstracts(context.Background(), applicabilityBaselineStubModel{}, "2026-12-06", run, nil, false); err != nil {
				t.Fatalf("runLiftAbstracts: %v", err)
			}
			if err := c.runReviewImpact(context.Background(), applicabilityBaselineStubModel{}, "2026-12-06", run, nil, false); err != nil {
				t.Fatalf("runReviewImpact: %v", err)
			}
			entriesJSON, eventsJSON = marshalStateAndEvents(t, c)
			snaps = readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
			return entriesJSON, eventsJSON, run, snaps
		}
		offE, offEv, _, _ := runPath(ApplicabilityMergeOff, "")
		for _, tc := range []struct{ name, cfg, env string }{
			{"shadow", ApplicabilityMergeShadow, ""},
			{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
		} {
			gotE, gotEv, run, snaps := runPath(tc.cfg, tc.env)
			assertParity(t, tc.name, offE, offEv, gotE, gotEv)
			if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("%s: expected shadow_decision_panic=0, got %+v", tc.name, run.Counts)
			}
			sawAvoided := false
			for _, sn := range snaps {
				if sn.Kind == "run_summary" && len(sn.WeeklyMutationsAvoided) > 0 {
					sawAvoided = true
					if sn.ShadowDecisionPanics == nil || *sn.ShadowDecisionPanics != 0 {
						t.Fatalf("%s: expected shadow_decision_panic=0 in weekly summary, got %+v", tc.name, sn)
					}
				}
			}
			if !sawAvoided {
				t.Fatalf("%s: expected weekly run_summary with weekly_mutations_avoided>0, got %+v", tc.name, snaps)
			}
		}
	})

	// 3. Cards path: cardDerive, cardAdvice, cardPortraitSummary (cards.go).
	//    In shadow mode, cards paths only call accumulateScopesForMode/recountWithMode
	//    (dispatching directly to legacy scope accumulation) and never invoke
	//    Observe/Merge shadow decision recording or settlement; therefore 0 shadow
	//    sidecar lines and 0 panics are expected.
	t.Run("cards", func(t *testing.T) {
		runPath := func(cfgMode, envMode string) (entriesJSON, eventsJSON []byte, resolvedMode string, run *store.Run, snaps []CurateShadowSnapshot) {
			t.Setenv(ApplicabilityMergeEnv, envMode)
			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			c.Cfg.ApplicabilityMerge = cfgMode
			c.Now = func() time.Time { return fixedNow }
			c.St.S.Entries["pm-1"] = &entry.Entry{
				ID: "pm-1", Facet: entry.People, Grain: entry.Action, Person: "person:kappa", Part: entry.PartFact,
				Text: "Owns release queue in ProjectAlpha", Status: entry.Stable, Origin: entry.Behavior,
				First: "2026-11-10", Last: "2026-11-10", Count: 1,
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p1", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
			}
			c.St.S.Entries["pm-2"] = &entry.Entry{
				ID: "pm-2", Facet: entry.People, Grain: entry.Action, Person: "person:kappa", Part: entry.PartFact,
				Text: "Prefers pear trees along the fence", Status: entry.Stable, Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				First: "2026-11-12", Last: "2026-11-12", Count: 1,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/p2", Day: "2026-11-12", Who: entry.WhoSelf, Role: "user"}},
			}
			line := &entry.Entry{
				ID: "pl-1", Facet: entry.People, Grain: entry.Class, Person: "person:kappa", Part: entry.PartFact,
				Text: "Owns release ops for ProjectAlpha", Status: entry.Stable, Origin: entry.Behavior,
				Members: []string{"pm-1", "pm-2"}, First: "2026-11-10", Last: "2026-11-12", Count: 2,
				Flags: []string{people.FlagCard},
			}
			c.St.S.Entries[line.ID] = line
			c.cardDerive(line)
			run = &store.Run{ID: "cards-parity", Counts: map[string]int{}}
			c.cardAdvice("person:kappa", []string{"person:kappa"}, "Water the pear saplings at dusk daily", run)
			c.cardAdvice("person:kappa", []string{"person:kappa"}, "Mulch the pear saplings before frost", run)
			c.cardPortraitSummary("person:kappa", []string{"person:kappa"}, "Coordinates release ops across projects", run)
			c.FlushShadowRun(run)
			entriesJSON, eventsJSON = marshalStateAndEvents(t, c)
			snaps = readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
			return entriesJSON, eventsJSON, c.applicabilityMergeMode(), run, snaps
		}
		offE, offEv, _, _, _ := runPath(ApplicabilityMergeOff, "")
		for _, tc := range []struct{ name, cfg, env string }{
			{"shadow", ApplicabilityMergeShadow, ""},
			{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
		} {
			gotE, gotEv, mode, run, snaps := runPath(tc.cfg, tc.env)
			assertParity(t, tc.name, offE, offEv, gotE, gotEv)
			if mode != ApplicabilityMergeShadow {
				t.Fatalf("%s: cards resolved mode = %q, want shadow", tc.name, mode)
			}
			if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("%s: cards expected shadow_decision_panic=0, got %+v", tc.name, run.Counts)
			}
			// Cards paths only invoke accumulateScopesForMode/recountWithMode and never emit shadow merge/settle decisions.
			if len(snaps) != 0 {
				t.Fatalf("%s: cards expected 0 shadow sidecar lines (no merge/settle decisions), got %+v", tc.name, snaps)
			}
		}
	})

	// 4. Cold-tier streaming_daily path: settleSubsetStreaming + classNeedsRecountWithLeavesForMode.
	t.Run("streaming_daily_cold_tier", func(t *testing.T) {
		t.Setenv("ENKEEP_COLD_TIER", "on")
		var activeDays []string
		startDay := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
		for i := 0; i < 200; i++ {
			activeDays = append(activeDays, startDay.AddDate(0, 0, i).Format("2006-01-02"))
		}
		activeDays = append(activeDays, "2026-12-06")

		runPath := func(cfgMode, envMode string) (entriesJSON, eventsJSON []byte, run *store.Run, snaps []CurateShadowSnapshot) {
			t.Setenv(ApplicabilityMergeEnv, envMode)
			dir := t.TempDir()
			st, err := store.Open(dir)
			if err != nil {
				t.Fatalf("store.Open: %v", err)
			}
			st.S.ActiveDays = slices.Clone(activeDays)
			st.S.Entries["ephem-c"] = &entry.Entry{
				ID: "ephem-c", Facet: entry.Workflow, Grain: entry.Action, Type: "task_note",
				Text: "Check cold queue metrics", Status: entry.Stable, Origin: entry.Behavior,
				Clock: entry.ClockEphemeral, MemoryClass: entry.ClassEphemeral,
				First: "2026-09-25", Last: "2026-10-01", Count: 2,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/ce1", Day: "2026-10-01", Who: entry.WhoSelf, Role: "user"}},
			}
			st.S.Entries["cm-1"] = &entry.Entry{
				ID: "cm-1", Facet: entry.Interaction, Grain: entry.Action, Parent: "cls-c",
				Status: entry.Candidate, Origin: entry.Behavior, First: "2026-08-01", Last: "2026-08-01", Count: 1,
				Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/c1", Day: "2026-08-01", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"}},
			}
			st.S.Entries["cm-2"] = &entry.Entry{
				ID: "cm-2", Facet: entry.Interaction, Grain: entry.Action, Parent: "cls-c",
				Status: entry.Candidate, Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				First: "2026-08-05", Last: "2026-08-05", Count: 1,
				Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}}, ScopeDefaulted: true,
				Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/c2", Day: "2026-08-05", Who: entry.WhoSelf, Role: "user"}},
			}
			st.S.Entries["cls-c"] = &entry.Entry{
				ID: "cls-c", Facet: entry.Interaction, Grain: entry.Class, Type: "diff",
				Text: "Show diff summary", Status: entry.Stable, Origin: entry.Behavior,
				Members: []string{"cm-1", "cm-2"}, First: "2026-08-01", Last: "2026-08-05", Count: 2,
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
			}
			st.Lock()
			if err := st.Save(); err != nil {
				st.Unlock()
				t.Fatalf("Save: %v", err)
			}
			if err := st.Retier("2026-12-06"); err != nil {
				st.Unlock()
				t.Fatalf("Retier: %v", err)
			}
			st.Unlock()
			_ = st.Close()

			st2, err := store.Open(dir)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			t.Cleanup(func() { _ = st2.Close() })
			cfg := Defaults()
			cfg.Language = "en"
			cfg.ApplicabilityMerge = cfgMode
			c := &Curator{St: st2, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return fixedNow }}
			run = &store.Run{ID: "stream-parity", Counts: map[string]int{}}
			c.St.Lock()
			c.settleSubsetStreaming("2026-12-06", run, nil)
			c.St.Unlock()
			entriesJSON, eventsJSON = marshalStateAndEvents(t, c)
			snaps = readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
			return entriesJSON, eventsJSON, run, snaps
		}
		offE, offEv, _, _ := runPath(ApplicabilityMergeOff, "")
		for _, tc := range []struct{ name, cfg, env string }{
			{"shadow", ApplicabilityMergeShadow, ""},
			{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
		} {
			gotE, gotEv, run, snaps := runPath(tc.cfg, tc.env)
			assertParity(t, tc.name, offE, offEv, gotE, gotEv)
			if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("%s: expected shadow_decision_panic=0, got %+v", tc.name, run.Counts)
			}
			if len(snaps) != 1 || snaps[0].Kind != "run_summary" ||
				snaps[0].QuietDormancyPreventedTotal < 1 || snaps[0].ClassScopeDiffs < 1 ||
				snaps[0].ShadowDecisionPanics == nil || *snaps[0].ShadowDecisionPanics != 0 {
				t.Fatalf("%s: streaming shadow must prove execution, got %+v", tc.name, snaps)
			}
		}
	})

	// 5. Forget path: Observe + File + forgetWithStatus (entries.go + proposals.go).
	//    forgetWithStatus only calls recountWithMode (dispatching to legacy under
	//    shadow) and emits zero shadow merge/settle decisions of its own.
	t.Run("forget", func(t *testing.T) {
		runPath := func(cfgMode, envMode string) (entriesJSON, eventsJSON []byte, resolvedMode string, run *store.Run, snaps []CurateShadowSnapshot) {
			t.Setenv(ApplicabilityMergeEnv, envMode)
			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			c.Cfg.ApplicabilityMerge = cfgMode
			c.Now = func() time.Time { return fixedNow }
			id1 := c.Observe(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Action, Text: "Verify staging config",
				Origin: entry.Behavior, OriginVersion: "daily/21@rules/5",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "ProjectAlpha"}},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/keep-f", Day: "2026-11-10", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"},
					{Source: entry.SrcAssistant, Ref: "chats/drop-f", Day: "2026-11-12", Workspace: "ProjectAlpha", Who: entry.WhoSelf, Role: "user"},
				},
			}, "r-f1")
			cls := c.create(&entry.Entry{
				Facet: entry.Interaction, Grain: entry.Class, Type: "check",
				Text: "Verify staging config class", Status: entry.Stable, Origin: entry.Behavior,
				Members: []string{id1},
			}, "r-f1")
			_ = cls
			if _, _, err := c.forgetWithStatus(func(ref string) bool { return ref == "chats/drop-f" }); err != nil {
				t.Fatalf("forgetWithStatus: %v", err)
			}
			run = &store.Run{ID: "r-f1", Counts: map[string]int{}}
			c.FlushShadowRun(run)
			entriesJSON, eventsJSON = marshalStateAndEvents(t, c)
			snaps = readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
			return entriesJSON, eventsJSON, c.applicabilityMergeMode(), run, snaps
		}
		offE, offEv, _, _, _ := runPath(ApplicabilityMergeOff, "")
		for _, tc := range []struct{ name, cfg, env string }{
			{"shadow", ApplicabilityMergeShadow, ""},
			{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
		} {
			gotE, gotEv, mode, run, snaps := runPath(tc.cfg, tc.env)
			assertParity(t, tc.name, offE, offEv, gotE, gotEv)
			if mode != ApplicabilityMergeShadow {
				t.Fatalf("%s: forget resolved mode = %q, want shadow", tc.name, mode)
			}
			if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("%s: forget expected shadow_decision_panic=0, got %+v", tc.name, run.Counts)
			}
			// forgetWithStatus (and first-time Observe creation) do not run shadow merge/settle decisions.
			if len(snaps) != 0 {
				t.Fatalf("%s: forget expected 0 shadow sidecar lines (no merge/settle decisions), got %+v", tc.name, snaps)
			}
		}
	})

	// 6. Seeds path: ImportSeeds (seeds.go).
	//    ImportSeeds writes seed entries directly via putNewEntry (no Observe/Merge
	//    shadow merge evaluation or settlement), so shadow emits 0 sidecar lines
	//    and 0 applies:* flags.
	t.Run("seeds", func(t *testing.T) {
		seedStub := stubModelFunc(func(_ context.Context, _ model.Request) (model.Response, error) {
			return model.Response{Text: `{"items":[{"i":0,"category":""},{"i":1,"category":""}]}`, Model: "stub"}, nil
		})
		runPath := func(cfgMode, envMode string) (entriesJSON, eventsJSON []byte, resolvedMode string, run *store.Run, snaps []CurateShadowSnapshot) {
			t.Setenv(ApplicabilityMergeEnv, envMode)
			c, _ := newCurator(t, seedStub, "shadow")
			c.Cfg.Language = "en"
			c.Cfg.ApplicabilityMerge = cfgMode
			c.Now = func() time.Time { return fixedNow }
			if _, err := c.ImportSeeds(context.Background(), SeedFormat{
				Source: settle.SystemPersona,
				Items: []SeedItem{
					{ID: "sg-p1", Kind: "rule", Text: "Always sweep the bakery before closing", Scope: "global", Confirmed: "2026-11-01", TrustLevel: entry.SeedTrustUserConfirmed},
					{ID: "sp-p1", Kind: "rule", Text: "Run alpha checks first", Scope: "project:ProjectAlpha", Confirmed: "2026-11-01", TrustLevel: entry.SeedTrustUserConfirmed},
				},
			}, true, 0); err != nil {
				t.Fatalf("ImportSeeds persona: %v", err)
			}
			if _, err := c.ImportSeeds(context.Background(), SeedFormat{
				Source: "legacy_platform",
				Items: []SeedItem{
					{ID: "ext-p1", Kind: "rule", Text: "Keep external archive guidance explicit", Scope: "global", Confirmed: "2026-11-01", TrustLevel: entry.SeedTrustUserConfirmed},
					{ID: "ext-p2", Kind: "rule", Text: "Keep external project guidance explicit", Scope: "project:ProjectAlpha", Confirmed: "2026-11-01", TrustLevel: entry.SeedTrustUserConfirmed},
				},
			}, true, 0); err != nil {
				t.Fatalf("ImportSeeds legacy_platform: %v", err)
			}
			run = &store.Run{ID: "seeds-parity", Counts: map[string]int{}}
			c.FlushShadowRun(run)
			entriesJSON, eventsJSON = marshalStateAndEvents(t, c)
			snaps = readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
			return entriesJSON, eventsJSON, c.applicabilityMergeMode(), run, snaps
		}
		offE, offEv, _, _, _ := runPath(ApplicabilityMergeOff, "")
		for _, tc := range []struct{ name, cfg, env string }{
			{"shadow", ApplicabilityMergeShadow, ""},
			{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
		} {
			gotE, gotEv, mode, run, snaps := runPath(tc.cfg, tc.env)
			assertParity(t, tc.name, offE, offEv, gotE, gotEv)
			if mode != ApplicabilityMergeShadow {
				t.Fatalf("%s: seeds resolved mode = %q, want shadow", tc.name, mode)
			}
			if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("%s: seeds expected shadow_decision_panic=0, got %+v", tc.name, run.Counts)
			}
			// ImportSeeds inserts via putNewEntry and emits zero shadow merge/settle decisions.
			if len(snaps) != 0 {
				t.Fatalf("%s: seeds expected 0 shadow sidecar lines (no merge/settle decisions), got %+v", tc.name, snaps)
			}
		}
	})

	// 7. Migrate path: Migrate (migrate.go:215 Pattern recountWithMode, :234 Trait recountWithMode).
	//    Migrate only calls recountWithMode (dispatching to legacy under shadow) and
	//    emits zero shadow merge/settle decisions.
	t.Run("migrate", func(t *testing.T) {
		runPath := func(cfgMode, envMode string) (entriesJSON, eventsJSON []byte, resolvedMode string, run *store.Run, snaps []CurateShadowSnapshot) {
			t.Setenv(ApplicabilityMergeEnv, envMode)
			c, _ := newCurator(t, nil, "shadow")
			c.Cfg.Language = "en"
			c.Cfg.ApplicabilityMerge = cfgMode
			c.Now = func() time.Time { return fixedNow }
			c.St.S.Judgements["j-m1"] = &store.Judgement{
				ID: "j-m1", Dimension: "决策", Claim: "Check rollout diff before merging",
				Choice: "Check rollout diff", Day: "2026-11-10", Prompt: "daily/7",
				Evidence: []store.Evidence{{Chat: "chats/persona-m1", Day: "2026-11-10", Role: "user", Quote: "Check rollout diff"}},
			}
			c.St.S.Patterns["p-m1"] = &store.Pattern{
				ID: "p-m1", Dimension: "决策", Name: "rollout-check", Definition: "Verify diffs before rollout",
				Members: []string{"j-m1"}, FirstSeen: "2026-11-10", LastSeen: "2026-11-10", Status: "active",
			}
			c.St.S.Traits["t-m1"] = &store.Trait{
				ID: "t-m1", Name: "careful-rollout", Definition: "Prefers explicit rollout verification",
				Patterns: []string{"p-m1"}, FirstSeen: "2026-11-10", LastSeen: "2026-11-10",
			}
			if _, err := c.Migrate(); err != nil {
				t.Fatalf("Migrate: %v", err)
			}
			run = &store.Run{ID: "migrate-parity", Counts: map[string]int{}}
			c.FlushShadowRun(run)
			entriesJSON, eventsJSON = marshalStateAndEvents(t, c)
			snaps = readJSONLLines[CurateShadowSnapshot](t, filepath.Join(c.St.Dir, ApplicabilityMergeShadowFile))
			return entriesJSON, eventsJSON, c.applicabilityMergeMode(), run, snaps
		}
		offE, offEv, _, _, _ := runPath(ApplicabilityMergeOff, "")
		for _, tc := range []struct{ name, cfg, env string }{
			{"shadow", ApplicabilityMergeShadow, ""},
			{"env_on_coerced", ApplicabilityMergeOff, ApplicabilityMergeOn},
		} {
			gotE, gotEv, mode, run, snaps := runPath(tc.cfg, tc.env)
			assertParity(t, tc.name, offE, offEv, gotE, gotEv)
			if mode != ApplicabilityMergeShadow {
				t.Fatalf("%s: migrate resolved mode = %q, want shadow", tc.name, mode)
			}
			if got, ok := run.Counts["shadow_decision_panic"]; !ok || got != 0 {
				t.Fatalf("%s: migrate expected shadow_decision_panic=0, got %+v", tc.name, run.Counts)
			}
			// Migrate only invokes recountWithMode on migrated Pattern/Trait classes and emits zero shadow merge/settle decisions.
			if len(snaps) != 0 {
				t.Fatalf("%s: migrate expected 0 shadow sidecar lines (no merge/settle decisions), got %+v", tc.name, snaps)
			}
		}
	})
}

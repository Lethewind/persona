package curate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
)

func TestClaimsSeedNewUpdateAndConservativeLegacy(t *testing.T) {
	now := "2026-12-06T09:00:00Z"
	today := "2026-12-06"

	// 1. Persona seed with empty Scope -> ss=defaulted (reads unknown, not unlimited).
	scEmpty, _ := seedScopes("")
	itEmpty := SeedItem{
		ID:        "s-empty",
		Kind:      "rule",
		Text:      "rinse greenhouse trays before seeding",
		Scope:     "",
		Confirmed: "2026-12-01",
	}
	eEmpty := seedNew("persona", itEmpty, entry.Interaction, scEmpty, nil, entry.SeedTrustUserConfirmed, "", now, today)
	if !eEmpty.ScopeDefaulted {
		t.Fatal("empty seed scope must set ScopeDefaulted=true")
	}
	if eEmpty.Claims == nil || len(eEmpty.Claims.G) != 1 {
		t.Fatalf("expected 1 claim group on confirmed seed, got %+v", eEmpty.Claims)
	}
	gEmpty := eEmpty.Claims.G[0]
	if gEmpty.K.Ss != entry.ClaimDefaulted || gEmpty.K.B != entry.ClaimBornSeedConfirmed || !gEmpty.K.D {
		t.Fatalf("empty seed key = %+v, want ss=defaulted b=seed_confirmed d=true", gEmpty.K)
	}
	if len(gEmpty.U) != 1 || gEmpty.U[0].R != "seed/persona/s-empty" {
		t.Fatalf("seed unit ref = %+v, want seed/persona/s-empty", gEmpty.U)
	}
	if !settle.ClaimGroupLegacyDefaultGlobal(gEmpty) {
		t.Fatal("empty-scope seed group (ss=defaulted) must read as unknown (LegacyDefaultGlobal=true)")
	}

	// 2. Persona seed with explicit Scope="global" -> ss=stated, b=seed_confirmed, d=true -> unlimited.
	scGlobal, _ := seedScopes("global")
	itPersonaGlobal := SeedItem{
		ID:        "s-global",
		Kind:      "rule",
		Text:      "label greenhouse seed trays by sow date",
		Scope:     "global",
		Confirmed: "2026-12-01",
	}
	eGlobal := seedNew("persona", itPersonaGlobal, entry.Interaction, scGlobal, nil, entry.SeedTrustUserConfirmed, "", now, today)
	if eGlobal.ScopeDefaulted {
		t.Fatal("explicit global seed must have ScopeDefaulted=false")
	}
	gGlobal := eGlobal.Claims.G[0]
	if gGlobal.K.Ss != entry.ClaimStated || gGlobal.K.B != entry.ClaimBornSeedConfirmed || !gGlobal.K.D {
		t.Fatalf("explicit persona global seed key = %+v, want ss=stated b=seed_confirmed d=true", gGlobal.K)
	}
	if settle.ClaimGroupLegacyDefaultGlobal(gGlobal) {
		t.Fatal("explicit global persona confirmed seed must read as unlimited (LegacyDefaultGlobal=false)")
	}

	// 3. External-platform seed records raw d=true from its Who=self row and preserves seed/oldnotebook RK,
	//    while reading conservatively as unknown (LegacyDefaultGlobal=true).
	eExternal := seedNew("oldnotebook", itPersonaGlobal, entry.Interaction, scGlobal, nil, entry.SeedTrustUserConfirmed, "", now, today)
	gExt := eExternal.Claims.G[0]
	if gExt.K.Ss != entry.ClaimStated || gExt.K.B != entry.ClaimBornSeedConfirmed || !gExt.K.D {
		t.Fatalf("external seed key = %+v, want ss=stated b=seed_confirmed d=true", gExt.K)
	}
	if len(gExt.P) != 1 || gExt.P[0].RK != "seed/oldnotebook" {
		t.Fatalf("external seed coord RK = %+v, want seed/oldnotebook", gExt.P)
	}
	if !settle.ClaimGroupLegacyDefaultGlobal(gExt) {
		t.Fatal("external-platform confirmed seed must read as unknown (LegacyDefaultGlobal=true)")
	}

	// 4. Legacy seed (Claims==nil, empty vs global indistinguishable) freezes as ss=legacy -> stays unknown.
	legacySeed := eGlobal.Clone()
	legacySeed.Claims = nil
	lc, err := entry.LegacyClaims(legacySeed, entry.ClaimBirthChannel(legacySeed))
	if err != nil {
		t.Fatalf("LegacyClaims on legacy seed: %v", err)
	}
	if !settle.ClaimGroupLegacyDefaultGlobal(lc.G[0]) {
		t.Fatal("legacy seed frozen group must stay conservative (LegacyDefaultGlobal=true)")
	}

	// 5. updateSeed refreshes scope/text and keeps Claims readable.
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	c.St.S.Entries[eEmpty.ID] = eEmpty
	scProj, _ := seedScopes("project:Greenhouse")
	itUpdated := itEmpty
	itUpdated.Scope = "project:Greenhouse"
	itUpdated.Text = "rinse greenhouse trays in warm water before seeding"
	c.updateSeed(eEmpty, itUpdated, scProj, nil, entry.SeedTrustUserConfirmed, "2026-12-07T09:00:00Z", "2026-12-07")
	c.St.Unlock()

	if eEmpty.Claims == nil || len(eEmpty.Claims.G) != 1 || eEmpty.Claims.G[0].K.Sc[0].K != entry.ScopeProject {
		t.Fatalf("updateSeed did not refresh Claims group: %+v", eEmpty.Claims)
	}
	if ok, why := eEmpty.Claims.ReadableFor(eEmpty.Evidence); !ok {
		t.Fatalf("updated seed Claims not readable: %s", why)
	}
}

func TestClaimsProposalHighLeverageUpdatesClaimsAndSeen(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Now = func() time.Time { return time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC) }
	c.St.Lock()
	defer c.St.Unlock()

	for _, kind := range []string{"portrait_fact", "guardrail_new"} {
		e := &entry.Entry{
			ID:     "e-prop-" + kind,
			Facet:  entry.Persona,
			Grain:  entry.Class,
			Text:   "store dried herbs in dark glass jars (" + kind + ")",
			Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}},
			Status: entry.Candidate,
			Origin: entry.Seed,
			Seed:   &entry.SeedInfo{Source: "persona", ID: "sp-" + kind, Kind: "fact"},
		}
		c.St.S.Entries[e.ID] = e
		p := &store.Proposal{ID: "K-" + kind, Kind: kind}
		if err := c.applyHighLeverage(p, Change{EntryID: e.ID}, "r-prop", false); err != nil {
			t.Fatalf("applyHighLeverage(%s): %v", kind, err)
		}
		got := c.St.S.Entries[e.ID]
		if got.Claims == nil || !got.Claims.HasUnit("proposal/"+p.ID) {
			t.Fatalf("proposal %s did not record proposal unit in Claims: %+v", kind, got.Claims)
		}
		if ok, why := got.Claims.ReadableFor(got.Evidence); !ok {
			t.Fatalf("proposal %s Claims not readable: %s", kind, why)
		}
	}
}

func TestClaimsForgetTrimmedUnitColdArchiveAndMonotonicCount(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()

	// 1. Entry with 65 sightings: chats/orchard-001 rotates out of Evidence (60-row cap)
	//    but stays inside Claims. Forgetting "orchard" must still scrub Claims & keep Count=65!
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	var trimID string
	for i := 1; i <= 65; i++ {
		month := 10
		dayNum := i
		if i > 31 {
			month = 11
			dayNum = i - 31
		}
		if dayNum > 30 {
			month = 12
			dayNum -= 30
		}
		day := fmt.Sprintf("2026-%02d-%02d", month, dayNum)
		ref := fmt.Sprintf("chats/garden-%03d", i)
		if i == 1 {
			ref = "chats/orchard-001"
		}
		trimID = c.Observe(synthGardenObsEntry("prune tomato suckers every week", ref, day, sc, false, nil), "r-trim")
	}

	// 2. Seed (Class grain) entry that also absorbed a behavior sighting (Count=2).
	//    Forgetting the behavior sighting MUST NOT drop Seed.Count from 2 to 1!
	seed := seedNew("persona", SeedItem{
		ID:        "s-count",
		Kind:      "rule",
		Text:      "wash garden shears after pruning",
		Scope:     "global",
		Confirmed: "2026-11-01",
	}, entry.Interaction, []entry.Scope{{Kind: entry.ScopeGlobal}}, nil, entry.SeedTrustUserConfirmed, "", "2026-11-01T08:00:00Z", "2026-11-01")
	seed.Evidence = append(seed.Evidence, entry.Evidence{
		Source: entry.SrcChat,
		Ref:    "chats/orchard-001",
		Day:    "2026-11-05",
		N:      2,
		Who:    entry.WhoSelf,
		Role:   "user",
		Quote:  "wash garden shears after pruning",
	})
	seed.Count = 2
	seed.Claims = nil // simulate pre-claims seed with mixed behavior row before freeze
	c.St.S.Entries[seed.ID] = seed

	// 3. Also write an archive/entries-cold.jsonl line holding chats/orchard-001 in Claims only.
	coldDir := filepath.Join(c.St.Dir, "archive")
	if err := os.MkdirAll(coldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	coldClaims := entry.NewClaims()
	coldObs1, _ := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/orchard-001", "2026-10-01", false, syntheticGardenCoord("greenhouse"),
	)
	coldObs2, _ := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/library-keep", "2026-10-02", false, syntheticGardenCoord("library"),
	)
	_, _ = coldClaims.Observe(coldObs1)
	_, _ = coldClaims.Observe(coldObs2)
	coldEv := []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/library-keep", Day: "2026-10-02", N: 1, Who: entry.WhoSelf, Role: "user", Quote: "keep me"}}
	coldClaims.SetSeen(coldEv)
	coldLine, _ := json.Marshal(&entry.Entry{
		ID:       "e-cold-archive-garden",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     "archive entry holding rotated unit in claims",
		Origin:   entry.Behavior,
		Evidence: coldEv,
		Claims:   coldClaims,
	})
	coldPath := filepath.Join(coldDir, "entries-cold.jsonl")
	if err := os.WriteFile(coldPath, append(coldLine, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := c.St.Save(); err != nil {
		t.Fatal(err)
	}
	c.St.Unlock()

	if _, err := c.Forget("orchard"); err != nil {
		t.Fatalf("Forget(orchard): %v", err)
	}

	// Verify trimmed entry scrubbed orchard-001 from Claims, stayed readable, and kept Count=65.
	gotTrim := c.St.S.Entries[trimID]
	if gotTrim.Claims.HasUnit("chats/orchard-001") {
		t.Fatal("trimmed-out forgotten unit still present in Claims")
	}
	if !gotTrim.Claims.HasUnit("chats/garden-065") {
		t.Fatal("unrelated unit wrongly removed from Claims")
	}
	if gotTrim.Count != 65 {
		t.Fatalf("Action Count dropped on forget: got %d, want 65", gotTrim.Count)
	}
	if ok, why := gotTrim.Claims.ReadableFor(gotTrim.Evidence); !ok {
		t.Fatalf("Claims not readable after forget: %s", why)
	}

	// Verify Seed (Class) entry kept Count=2 so LegacyClaims computes Tr=1 and clears b!
	gotSeed := c.St.S.Entries[seed.ID]
	if gotSeed.Count != 2 {
		t.Fatalf("Seed Class Count dropped on forget: got %d, want 2", gotSeed.Count)
	}
	lcSeed, err := entry.LegacyClaims(gotSeed, entry.ClaimBirthChannel(gotSeed))
	if err != nil {
		t.Fatal(err)
	}
	if lcSeed.G[0].Tr != 1 || lcSeed.G[0].K.B != "" {
		t.Fatalf("Seed frozen after forgetting mixed behavior row must have Tr=1 and B=\"\", got Tr=%d B=%q", lcSeed.G[0].Tr, lcSeed.G[0].K.B)
	}

	// Verify event log contains zero trace of orchard-001 in ClObs/ClSet/Entry.Claims and replays identically.
	rawEvents, err := os.ReadFile(filepath.Join(c.St.Dir, "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawEvents), "orchard-001") {
		t.Fatal("events.jsonl still references forgotten unit orchard-001")
	}
	evs, err := c.St.Events()
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := ReplayEntries(evs)
	if err != nil {
		t.Fatal(err)
	}
	assertClaimsByteEqual(t, "Forget replay", replayed[trimID].Claims, gotTrim.Claims)

	// Verify archive/entries-cold.jsonl scrubbed orchard-001 from Claims and updated Seen.
	coldRaw, err := os.ReadFile(coldPath)
	if err != nil {
		t.Fatal(err)
	}
	var gotCold entry.Entry
	if err := json.Unmarshal(coldRaw, &gotCold); err != nil {
		t.Fatal(err)
	}
	if gotCold.Claims.HasUnit("chats/orchard-001") || !gotCold.Claims.HasUnit("chats/library-keep") {
		t.Fatalf("archive/entries-cold.jsonl did not scrub Claims cleanly: %+v", gotCold.Claims)
	}
	if ok, why := gotCold.Claims.ReadableFor(gotCold.Evidence); !ok {
		t.Fatalf("cold archive Claims not readable after scrub: %s", why)
	}
}

func TestClaimsMigrateNeverDecreasesCount(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	c.St.S.Patterns["pat-garden"] = &store.Pattern{
		ID:         "pat-garden",
		Name:       "MorningWatering",
		Dimension:  "沟通",
		Definition: "water greenhouse seedlings before sunrise",
		Count:      7,
		Inherited:  9,
		Status:     "habitual",
		FirstSeen:  "2026-10-01",
		LastSeen:   "2026-11-15",
		Prior: []store.Evidence{
			{Chat: "chats/garden-club", Day: "2026-10-01", N: 1, Speaker: "gardener", Role: "user", Quote: "water seedlings early"},
		},
	}
	c.St.S.Rules["rule-library"] = &store.Rule{
		ID:        "rule-library",
		Text:      "return botanical books to the north shelf",
		Scope:     "global",
		Count:     5,
		Status:    "active",
		FirstSeen: "2026-10-01",
		LastSeen:  "2026-11-15",
		Evidence: []store.Evidence{
			{Chat: "chats/library-desk", Day: "2026-10-01", N: 1, Speaker: "librarian", Role: "user", Quote: "north shelf"},
		},
	}
	if _, err := c.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	var sawPat, sawRule bool
	for _, e := range c.St.S.Entries {
		switch e.Text {
		case "water greenhouse seedlings before sunrise":
			sawPat = true
			if e.Count < 9 {
				t.Fatalf("migrated pattern Count dropped: got %d, want >= 9", e.Count)
			}
		case "return botanical books to the north shelf":
			sawRule = true
			if e.Count < 5 {
				t.Fatalf("migrated rule Count dropped: got %d, want >= 5", e.Count)
			}
		}
	}
	if !sawPat || !sawRule {
		t.Fatalf("missing migrated entries: sawPat=%v sawRule=%v", sawPat, sawRule)
	}
}

func TestClaimsLiveDeltaDrainAndNightlyRereadOverride(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Now = func() time.Time { return time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC) }

	// Build a daytime fast-path event carrying strictly this fast sighting's ClaimObs (k1 = Pantry).
	fastEntry := synthGardenObsEntry("check kitchen compost bin nightly", "chats/kitchen-notes", "2026-12-06", []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}, false, nil)
	fastEntry.ID = EntryID(fastEntry.Facet, fastEntry.Grain, fastEntry.Text, "")
	fastObs := initNewEntryClaims(fastEntry)
	if len(fastObs) != 1 {
		t.Fatalf("expected 1 fast ClaimObs, got %d", len(fastObs))
	}

	// Append daytime fast event to live-delta.jsonl (exact production path before nightly run).
	if _, _, err := c.St.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:     store.LiveDeltaFastObserve,
		At:       "2026-12-06T14:00:00Z",
		Day:      "2026-12-06",
		RunID:    "fast-1",
		Entry:    fastEntry.Clone(),
		ClaimObs: fastObs,
	}); err != nil {
		t.Fatalf("LiveDelta Append: %v", err)
	}

	// Nightly authoritative pass in production order:
	// 1) drain pending LiveDelta BEFORE beginDailyClaimsReread;
	// 2) open reread round, forget (unit, day), insert authoritative k2 (Bakehouse+lt), finish round;
	// 3) post-digest drain must NOT resurrect daytime k1.
	c.St.Lock()
	preSeq, _, err := c.drainLiveDeltaLocked()
	if err != nil {
		c.St.Unlock()
		t.Fatalf("pre-digest drainLiveDeltaLocked: %v", err)
	}
	got := c.St.S.Entries[fastEntry.ID]
	if got == nil || got.Claims == nil || !got.Claims.HasUnitDay("chats/kitchen-notes", "2026-12-06") {
		c.St.Unlock()
		t.Fatalf("pre-digest drain did not persist daytime Claims: %+v", got)
	}

	c.beginDailyClaimsReread("2026-12-06", "daily/21", "rules/5", "daily-2026-12-06")
	c.forgetClaimsForUnitDayOnce("chats/kitchen-notes", "2026-12-06")
	if got = c.St.S.Entries[fastEntry.ID]; got.Claims.HasUnitDay("chats/kitchen-notes", "2026-12-06") {
		c.St.Unlock()
		t.Fatal("nightly authoritative pass did not forget daytime fast-path sighting")
	}
	if ok, why := got.Claims.ReadableFor(got.Evidence); !ok {
		c.St.Unlock()
		t.Fatalf("Claims must stay readable after nightly forget: %s", why)
	}

	c.Observe(synthGardenObsEntry("check kitchen compost bin nightly", "chats/kitchen-notes", "2026-12-06", []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakehouse"}}, true, nil), "daily-2026-12-06")
	// Second part of the same unit in the same round MUST NOT forget part 1's new group.
	c.forgetClaimsForUnitDayOnce("chats/kitchen-notes", "2026-12-06")
	c.finishClaimsReread()

	// Post-digest drain (production order before consolidation/save) must stay idempotent and never bring back k1.
	endSeq, _, err := c.drainLiveDeltaLocked()
	if err != nil {
		c.St.Unlock()
		t.Fatalf("post-digest drainLiveDeltaLocked: %v", err)
	}
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	if err := c.truncateLiveDeltaAfterPublish(max(preSeq, endSeq)); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.St.Unlock()

	final := c.St.S.Entries[fastEntry.ID]
	if len(final.Claims.G) != 1 || final.Claims.G[0].K.Sc[0].N != "bakehouse" || final.Claims.G[0].K.T == nil || !final.Claims.G[0].K.T.Lt {
		t.Fatalf("expected only authoritative nightly Bakehouse+lt group, got %+v", final.Claims.G)
	}
	if c.St.S.ClaimsReread != nil {
		t.Fatalf("ClaimsReread must be cleared on finishClaimsReread, got %v", c.St.S.ClaimsReread)
	}
}

func TestClaimsSeedUpdateAndProposalOnlyObserveOwnUnit(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Now = func() time.Time { return time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC) }
	c.St.Lock()
	defer c.St.Unlock()

	// 1. Seed counterexample: behavior entry A (project:GreenhouseW) merges into Seed S (global),
	//    then S is re-imported via updateSeed. A's unit MUST stay only in project:GreenhouseW and
	//    NEVER be duplicated or widened into a global+stated+d group.
	scGlobal, _ := seedScopes("global")
	it := SeedItem{
		ID:        "s-mix-1",
		Kind:      "rule",
		Text:      "check conservatory latch every evening",
		Scope:     "global",
		Confirmed: "2026-12-01",
	}
	seed := seedNew("persona", it, entry.Interaction, scGlobal, nil, entry.SeedTrustUserConfirmed, "", "2026-12-01T08:00:00Z", "2026-12-01")
	c.St.S.Entries[seed.ID] = seed

	behID := c.Observe(synthGardenObsEntry("lock conservatory latch at dusk", "chats/garden-w", "2026-12-02", []entry.Scope{{Kind: entry.ScopeProject, Name: "GreenhouseW"}}, false, nil), "r-beh")
	if err := c.Merge(behID, seed.ID, "same conservatory habit", "r-merge"); err != nil {
		t.Fatalf("Merge: %v", err)
	}
	c.updateSeed(c.St.S.Entries[seed.ID], it, scGlobal, nil, entry.SeedTrustUserConfirmed, "2026-12-07T10:00:00Z", "2026-12-07")

	gotSeed := c.St.S.Entries[seed.ID]
	if ok, why := gotSeed.Claims.ReadableFor(gotSeed.Evidence); !ok {
		t.Fatalf("seed Claims not readable after updateSeed: %s", why)
	}
	behGroupMatches := 0
	for _, g := range gotSeed.Claims.G {
		hasBeh := false
		for _, u := range g.U {
			if u.R == "chats/garden-w" {
				hasBeh = true
			}
		}
		if hasBeh {
			behGroupMatches++
			if len(g.K.Sc) != 1 || g.K.Sc[0].K != entry.ScopeProject || g.K.Sc[0].N != "greenhousew" {
				t.Fatalf("behavior unit widened or moved out of project:greenhousew on updateSeed: %+v", g.K)
			}
		}
		if g.K.B == "" && g.K.D && g.K.Ss == entry.ClaimStated && len(g.K.Sc) == 1 && g.K.Sc[0].K == entry.ScopeGlobal {
			t.Fatalf("unexpected widened global+stated+d behavior group on seed: %+v", g)
		}
	}
	if behGroupMatches != 1 {
		t.Fatalf("expected chats/garden-w in exactly 1 group, found in %d: %+v", behGroupMatches, gotSeed.Claims.G)
	}

	// 2. Unfrozen legacy seed (Claims == nil) holding both seed row and merged behavior row:
	//    updateSeed must freeze legacy first, forget only seedUnit, and observe only seedUnit.
	legacySeed := seedNew("persona", SeedItem{
		ID:        "s-mix-legacy",
		Kind:      "rule",
		Text:      "sweep greenhouse flagstones on Fridays",
		Scope:     "global",
		Confirmed: "2026-11-10",
	}, entry.Interaction, scGlobal, nil, entry.SeedTrustUserConfirmed, "", "2026-11-10T08:00:00Z", "2026-11-10")
	legacySeed.Evidence = append(legacySeed.Evidence, entry.Evidence{
		Source:       entry.SrcChat,
		Ref:          "chats/garden-legacy-w",
		Day:          "2026-11-12",
		N:            2,
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: entry.SessionDirectHuman,
		Workspace:    "greenhouse-w",
	})
	legacySeed.Count = 2
	legacySeed.Claims = nil
	c.St.S.Entries[legacySeed.ID] = legacySeed

	c.updateSeed(legacySeed, SeedItem{
		ID:        "s-mix-legacy",
		Kind:      "rule",
		Text:      "sweep greenhouse flagstones on Fridays",
		Scope:     "global",
		Confirmed: "2026-11-10",
	}, scGlobal, nil, entry.SeedTrustUserConfirmed, "2026-12-07T10:00:00Z", "2026-12-07")
	if ok, why := legacySeed.Claims.ReadableFor(legacySeed.Evidence); !ok {
		t.Fatalf("legacy seed Claims not readable after updateSeed: %s", why)
	}
	legacyBehGroups := 0
	for _, g := range legacySeed.Claims.G {
		for _, u := range g.U {
			if u.R == "chats/garden-legacy-w" {
				legacyBehGroups++
				if g.K.Ss != entry.ClaimLegacy || !g.Dg || g.K.B != "" {
					t.Fatalf("legacy behavior row must stay in degraded legacy group with empty b, got %+v", g)
				}
			}
		}
	}
	if legacyBehGroups != 1 {
		t.Fatalf("expected chats/garden-legacy-w in exactly 1 legacy group, got %d: %+v", legacyBehGroups, legacySeed.Claims.G)
	}

	// 3. Confirmation proposal on an unfrozen entry with prior Count > 0 must freeze legacy first.
	propHost := &entry.Entry{
		ID:     "e-prop-legacy-count",
		Facet:  entry.Persona,
		Grain:  entry.Class,
		Text:   "keep kitchen knives on the cedar rack",
		Scopes: []entry.Scope{{Kind: entry.ScopeGlobal}},
		Status: entry.Candidate,
		Origin: entry.Seed,
		Count:  3,
		Seed:   &entry.SeedInfo{Source: "persona", ID: "sp-count", Kind: "fact"},
	}
	c.St.S.Entries[propHost.ID] = propHost
	if err := c.applyHighLeverage(&store.Proposal{ID: "K-cnt", Kind: "portrait_fact"}, Change{EntryID: propHost.ID}, "r-prop-cnt", false); err != nil {
		t.Fatalf("applyHighLeverage: %v", err)
	}
	gotProp := c.St.S.Entries[propHost.ID]
	if ok, why := gotProp.Claims.ReadableFor(gotProp.Evidence); !ok {
		t.Fatalf("proposal host Claims not readable: %s", why)
	}
	var sawFrozenTr, sawProposalUnit bool
	for _, g := range gotProp.Claims.G {
		if g.K.Ss == entry.ClaimLegacy && g.Tr == 3 && g.K.B == "" {
			sawFrozenTr = true
		}
		for _, u := range g.U {
			if u.R == "proposal/K-cnt" {
				sawProposalUnit = true
			}
		}
	}
	if !sawFrozenTr || !sawProposalUnit {
		t.Fatalf("proposal confirmation must freeze prior Count into legacy group and add proposal unit: %+v", gotProp.Claims.G)
	}
}

func TestClaimsLiveDeltaForgetEpochSkipsForgottenSourceAndClearsWhenQuiescent(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Now = func() time.Time { return time.Date(2026, 12, 7, 11, 0, 0, 0, time.UTC) }

	// Seed primary state with an orchard entry and publish initial snapshot (ForgetEpoch == 0).
	c.St.Lock()
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	orchardID := c.Observe(synthGardenObsEntry("prune orchard pear branches in winter", "chats/orchard-01", "2026-12-07", sc, false, nil), "r1")
	keepID := c.Observe(synthGardenObsEntry("catalog library herbarium sheets", "chats/library-01", "2026-12-07", sc, false, nil), "r2")
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	snapBeforeForget := c.St.S.Entries[orchardID].Clone()
	baseEpoch := c.St.S.ForgetEpoch
	c.St.Unlock()

	if baseEpoch != 0 {
		t.Fatalf("initial ForgetEpoch = %d, want 0", baseEpoch)
	}

	// Build a fast-path event snapshotted BEFORE Forget("orchard") carrying orchard's Evidence + ClaimObs.
	staleObs, rejected := buildClaimObservations(snapBeforeForget)
	if rejected || len(staleObs) != 1 {
		t.Fatalf("unexpected staleObs: len=%d rejected=%v", len(staleObs), rejected)
	}
	staleEv := store.LiveDeltaEvent{
		Kind:            store.LiveDeltaFastObserve,
		At:              "2026-12-07T11:00:00Z",
		Day:             "2026-12-07",
		RunID:           "fast-before-forget",
		Entry:           snapBeforeForget,
		BaseForgetEpoch: baseEpoch,
		ClaimObs:        staleObs,
	}

	// Hold fastMu across Forget("orchard") to represent the in-flight RunFast holding
	// the pre-forget snapshot (BaseForgetEpoch == 0): ForgetSources must retain
	// ForgottenSources["orchard"] = 1 so the arriving stale event is blocked.
	c.fastMu.Lock()
	if _, err := c.Forget("orchard"); err != nil {
		c.fastMu.Unlock()
		t.Fatalf("Forget(orchard): %v", err)
	}
	if c.St.S.ForgetEpoch != 1 {
		c.fastMu.Unlock()
		t.Fatalf("ForgetEpoch after Forget(orchard) = %d, want 1", c.St.S.ForgetEpoch)
	}
	if c.St.S.ForgottenSources["orchard"] != 1 {
		c.fastMu.Unlock()
		t.Fatalf("ForgottenSources after Forget(orchard) while fastMu held = %+v, want orchard:1", c.St.S.ForgottenSources)
	}
	if c.St.S.Entries[orchardID] != nil {
		c.fastMu.Unlock()
		t.Fatal("orchard entry was not deleted by Forget")
	}

	// Fast-path finishes, appends the stale event to live-delta.jsonl, and releases fastMu.
	if _, _, err := c.St.LiveDelta().Append(staleEv); err != nil {
		c.fastMu.Unlock()
		t.Fatalf("LiveDelta Append stale event: %v", err)
	}
	c.fastMu.Unlock()

	// Overlay view must ALSO suppress the forgotten source before drain runs.
	overlaid, _, _ := c.EffectiveState(c.St.S)
	if overlaid.Entries[orchardID] != nil {
		t.Fatalf("EffectiveState resurrected forgotten orchard entry: %+v", overlaid.Entries[orchardID])
	}

	// Drain live-delta via ReplayLiveDelta: must skip forgotten orchard AND clear ForgottenSources once quiescent.
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta: %v", err)
	}
	if c.St.S.Entries[orchardID] != nil {
		t.Fatalf("ReplayLiveDelta resurrected forgotten orchard entry: %+v", c.St.S.Entries[orchardID])
	}
	if c.St.S.Entries[keepID] == nil {
		t.Fatal("unrelated library entry was lost")
	}
	if len(c.St.S.ForgottenSources) != 0 {
		t.Fatalf("ForgottenSources must be cleared once live-delta is empty, got %+v", c.St.S.ForgottenSources)
	}
	if c.St.S.ForgetEpoch != 1 {
		t.Fatalf("ForgetEpoch must not regress after clearing ForgottenSources: got %d, want 1", c.St.S.ForgetEpoch)
	}
	rawState, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawState), `"forgotten_sources"`) {
		t.Fatalf("quiescent state.json should omit forgotten_sources: %s", rawState)
	}

	// Next forget while idle (no in-flight RunFast) must advance ForgetEpoch monotonically
	// to 2 AND clear ForgottenSources before Save+Publish so state.json omits it immediately.
	if _, err := c.Forget("library"); err != nil {
		t.Fatalf("Forget(library): %v", err)
	}
	if c.St.S.ForgetEpoch != 2 {
		t.Fatalf("ForgetEpoch after second forget = %d, want 2", c.St.S.ForgetEpoch)
	}
	if len(c.St.S.ForgottenSources) != 0 {
		t.Fatalf("idle ForgetSources must clear ForgottenSources before Save+Publish, got %+v", c.St.S.ForgottenSources)
	}
	rawAfterSecond, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAfterSecond), `"forgotten_sources"`) {
		t.Fatalf("idle ForgetSources left forgotten_sources in state.json: %s", rawAfterSecond)
	}
}

func TestClaimsForgetKeepsEntryWhenSurvivingUnitOnlyInClaims(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	// Sighting 1 is library-keep (will rotate out of 60-line Evidence, surviving only in Claims).
	// Sightings 2..61 are orchard-002..061 (all 60 surviving Evidence rows match "orchard").
	id := c.Observe(synthGardenObsEntry("sterilize pruning shears between beds", "chats/library-keep", "2026-10-01", sc, false, nil), "r-1")
	for i := 2; i <= 61; i++ {
		month := 10
		dayNum := i
		if i > 31 {
			month = 11
			dayNum = i - 31
		}
		day := fmt.Sprintf("2026-%02d-%02d", month, dayNum)
		ref := fmt.Sprintf("chats/orchard-%03d", i)
		c.Observe(synthGardenObsEntry("sterilize pruning shears between beds", ref, day, sc, false, nil), fmt.Sprintf("r-%d", i))
	}

	// Also seed archive/entries-cold.jsonl with an Action entry whose surviving unit is only in Claims.
	coldDir := filepath.Join(c.St.Dir, "archive")
	if err := os.MkdirAll(coldDir, 0o700); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	coldClaims := entry.NewClaims()
	oKeep, _ := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/library-cold-keep", "2026-09-01", false, syntheticGardenCoord("greenhouse"),
	)
	oDrop, _ := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/orchard-cold-drop", "2026-10-02", false, syntheticGardenCoord("greenhouse"),
	)
	_, _ = coldClaims.Observe(oKeep)
	_, _ = coldClaims.Observe(oDrop)
	coldEv := []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/orchard-cold-drop", Day: "2026-10-02", N: 1, Who: entry.WhoSelf, Role: "user"}}
	coldClaims.SetSeen(coldEv)
	coldLine, _ := json.Marshal(&entry.Entry{
		ID:       "e-cold-keep-via-claims",
		Facet:    entry.Interaction,
		Grain:    entry.Action,
		Text:     "cold entry surviving via claims unit",
		Origin:   entry.Behavior,
		Count:    61,
		Evidence: coldEv,
		Claims:   coldClaims,
	})
	coldPath := filepath.Join(coldDir, "entries-cold.jsonl")
	if err := os.WriteFile(coldPath, append(coldLine, '\n'), 0o600); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}

	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.St.Unlock()

	if _, err := c.Forget("orchard"); err != nil {
		t.Fatalf("Forget(orchard): %v", err)
	}

	got := c.St.S.Entries[id]
	if got == nil {
		t.Fatal("entry with surviving trimmed-out Claims unit was wrongly deleted on Forget")
	}
	if len(got.Evidence) != 0 {
		t.Fatalf("expected 0 surviving Evidence rows, got %d", len(got.Evidence))
	}
	if !got.Claims.HasUnit("chats/library-keep") || got.Claims.HasUnit("chats/orchard-002") {
		t.Fatalf("Claims units unexpected after Forget: %v", got.Claims.Units())
	}
	if ok, why := got.Claims.ReadableFor(got.Evidence); !ok {
		t.Fatalf("Claims not readable with empty Evidence after Forget: %s", why)
	}
	if got.Count != 61 {
		t.Fatalf("Count dropped on Forget: got %d, want 61", got.Count)
	}

	// Verify cold archive entry also survived via its non-matching Claims unit.
	rawCold, err := os.ReadFile(coldPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(strings.TrimSpace(string(rawCold))) == 0 {
		t.Fatal("cold archive entry with surviving Claims unit was wrongly deleted")
	}
	var gotCold entry.Entry
	if err := json.Unmarshal(rawCold, &gotCold); err != nil {
		t.Fatal(err)
	}
	if !gotCold.Claims.HasUnit("chats/library-cold-keep") || gotCold.Claims.HasUnit("chats/orchard-cold-drop") {
		t.Fatalf("cold archive Claims units unexpected: %v", gotCold.Claims.Units())
	}
	if ok, why := gotCold.Claims.ReadableFor(gotCold.Evidence); !ok {
		t.Fatalf("cold archive Claims not readable: %s", why)
	}
}

func TestClaimsMemberBackedBehaviorClassCountTracksSurvivingMembers(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	m1 := c.Observe(synthGardenObsEntry("mist orchid roots in the morning", "chats/orchard-m1", "2026-11-01", sc, false, nil), "r1")
	m2 := c.Observe(synthGardenObsEntry("mist orchid roots with rainwater", "chats/library-m2", "2026-11-02", sc, false, nil), "r2")
	cls := &entry.Entry{
		ID:      "cls-orchid-mist",
		Facet:   entry.Interaction,
		Grain:   entry.Class,
		Text:    "mist orchid roots gently",
		Origin:  entry.Behavior,
		Status:  entry.Stable,
		Members: []string{m1, m2},
	}
	recount(c.St.S, cls)
	c.St.S.Entries[cls.ID] = cls
	if cls.Count != 2 {
		c.St.Unlock()
		t.Fatalf("initial member-backed Behavior class Count = %d, want 2", cls.Count)
	}
	c.St.Unlock()

	if _, err := c.Forget("orchard"); err != nil {
		t.Fatalf("Forget(orchard): %v", err)
	}
	gotCls := c.St.S.Entries[cls.ID]
	if gotCls == nil || gotCls.Count != 1 || len(gotCls.Members) != 1 {
		t.Fatalf("member-backed Behavior class should recount to 1 surviving member, got count=%d members=%v", gotCls.Count, gotCls.Members)
	}
}

func TestClaimsLiveDeltaFastBaseEpochUsesSnapshotNotInMemory(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	c.Now = func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }

	c.St.Lock()
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	orchardEntry := synthGardenObsEntry("prune orchard cherry suckers in spring", "chats/orchard-race", "2026-12-07", sc, false, nil)
	orchardID := c.Observe(orchardEntry, "r1")
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	snapEntry := c.St.S.Entries[orchardID].Clone()
	c.St.Unlock()

	// Simulate ForgetSources in progress: in-memory forget epoch bumped BEFORE Publish,
	// while the published snapshot still predates the forget (ForgetEpoch == 0).
	c.recordForgetSourcesInMemory([]string{"orchard"}, c.St.S.ForgetEpoch)
	c.St.Lock()
	delete(c.St.S.Entries, orchardID)
	c.St.Unlock()

	base := c.snapshotForFast()
	if base.ForgetEpoch != 0 {
		t.Fatalf("snapshotForFast().ForgetEpoch = %d, want 0 (pre-forget published snapshot)", base.ForgetEpoch)
	}

	staleObs, rejected := buildClaimObservations(snapEntry)
	if rejected || len(staleObs) != 1 {
		t.Fatalf("unexpected staleObs: len=%d rejected=%v", len(staleObs), rejected)
	}
	if _, _, err := c.St.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:            store.LiveDeltaFastObserve,
		At:              "2026-12-07T12:00:00Z",
		Day:             "2026-12-07",
		RunID:           "fast-in-forget-window",
		Entry:           snapEntry,
		BaseForgetEpoch: base.ForgetEpoch,
		ClaimObs:        staleObs,
	}); err != nil {
		t.Fatalf("LiveDelta Append: %v", err)
	}

	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta: %v", err)
	}
	if c.St.S.Entries[orchardID] != nil {
		t.Fatalf("forgotten orchard entry resurrected when base epoch used snapshot: %+v", c.St.S.Entries[orchardID])
	}
}

func TestClaimsLiveDeltaStaleFastEventAfterAuthoritativeReadMidRoundAndPostRound(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	c.Now = func() time.Time { return time.Date(2026, 12, 6, 23, 55, 0, 0, time.UTC) }

	unitRef := "chats/kitchen-race"
	day := "2026-12-06"
	text := "preheat stoneware baking sheet before loading loaves"
	scPantry := []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}
	scBakehouse := []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakehouse"}}
	scHerbBed := []entry.Scope{{Kind: entry.ScopeProject, Name: "HerbBed"}}

	// Publish initial pre-nightly snapshot (ForgetEpoch == 0).
	c.St.Lock()
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	c.St.Unlock()

	preSnap := c.snapshotForFast()
	if preSnap.ForgetEpoch != 0 {
		t.Fatalf("pre-nightly snapshot ForgetEpoch = %d, want 0", preSnap.ForgetEpoch)
	}

	makeFastEvent := func(runID string, lineN int, scopes []entry.Scope, baseEpoch uint64) store.LiveDeltaEvent {
		e := synthGardenObsEntry(text, unitRef, day, scopes, false, nil)
		e.Evidence[0].N = lineN
		e.ID = EntryID(e.Facet, e.Grain, e.Text, e.Person)
		obs, rejected := buildClaimObservations(e)
		if rejected || len(obs) != 1 {
			t.Fatalf("buildClaimObservations(%s): len=%d rejected=%v", runID, len(obs), rejected)
		}
		return store.LiveDeltaEvent{
			Kind:            store.LiveDeltaFastObserve,
			At:              "2026-12-06T23:55:00Z",
			Day:             day,
			RunID:           runID,
			Entry:           e,
			BaseForgetEpoch: baseEpoch,
			ClaimObs:        obs,
		}
	}

	// Two in-flight fast events snapshotted BEFORE the nightly authoritative read (BaseForgetEpoch == 0).
	evMid := makeFastEvent("fast-inflight-mid", 11, scPantry, preSnap.ForgetEpoch)
	evPost := makeFastEvent("fast-inflight-post", 12, scPantry, preSnap.ForgetEpoch)

	// Authoritative nightly pass reads (unitRef, day) and writes authoritative scope Bakehouse (k2).
	c.St.Lock()
	c.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-2026-12-06")
	c.forgetClaimsForUnitDayOnce(unitRef, day)
	nightlyEntry := synthGardenObsEntry(text, unitRef, day, scBakehouse, false, nil)
	nightlyEntry.Evidence[0].N = 1
	id := c.Observe(nightlyEntry, "daily-2026-12-06")
	if id == "" {
		c.St.Unlock()
		t.Fatal("nightly Observe failed")
	}

	// Case 1 (Mid-round landing): in-flight fast event arrives before round closes and drains mid-round.
	if _, _, err := c.St.LiveDelta().Append(evMid); err != nil {
		c.St.Unlock()
		t.Fatalf("Append evMid: %v", err)
	}
	midSeq, _, err := c.drainLiveDeltaKeepEpochsLocked()
	if err != nil {
		c.St.Unlock()
		t.Fatalf("mid-round drain: %v", err)
	}
	gotMid := c.St.S.Entries[id]
	if ok, why := gotMid.Claims.ReadableFor(gotMid.Evidence); !ok {
		c.St.Unlock()
		t.Fatalf("mid-round Claims not readable: %s", why)
	}
	if len(gotMid.Claims.G) != 1 || gotMid.Claims.G[0].K.Sc[0].N != "bakehouse" {
		c.St.Unlock()
		t.Fatalf("mid-round stale fast event must not insert Pantry group; got %+v", gotMid.Claims.G)
	}
	hasLine11 := false
	for _, ev := range gotMid.Evidence {
		if ev.N == 11 {
			hasLine11 = true
		}
	}
	if !hasLine11 {
		c.St.Unlock()
		t.Fatalf("mid-round stale fast event evidence row (N=11) must still be retained: %+v", gotMid.Evidence)
	}
	if c.St.S.AuthoritativeReadEpochs[claimRereadToken(unitRef, day)] == 0 {
		c.St.Unlock()
		t.Fatal("AuthoritativeReadEpochs must stay populated until Publish")
	}

	// Close round, persist, publish snapshot (ForgetEpoch == 1), and truncate evMid.
	c.finishClaimsReread()
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	if err := c.truncateLiveDeltaAfterPublish(midSeq); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.St.Unlock()

	if snap := c.Live.Snapshot(); snap == nil || snap.State == nil || snap.State.ForgetEpoch != 1 {
		t.Fatalf("published snapshot ForgetEpoch = %+v, want 1", snap)
	}

	// Case 2 (Post-round landing): in-flight fast event (BaseForgetEpoch == 0) lands AFTER round closed.
	if _, _, err := c.St.LiveDelta().Append(evPost); err != nil {
		t.Fatalf("Append evPost: %v", err)
	}
	// Overlay view before drain must ALSO suppress stale k1 while retaining N=12 evidence.
	overlaid, _, _ := c.EffectiveState(c.Live.Snapshot().State)
	ovEntry := overlaid.Entries[id]
	if ovEntry == nil || ovEntry.Claims == nil || len(ovEntry.Claims.G) != 1 || ovEntry.Claims.G[0].K.Sc[0].N != "bakehouse" {
		t.Fatalf("post-round overlay must suppress stale Pantry group; got %+v", ovEntry)
	}
	if ok, why := ovEntry.Claims.ReadableFor(ovEntry.Evidence); !ok {
		t.Fatalf("post-round overlay Claims not readable: %s", why)
	}
	hasOverlay12 := false
	for _, ev := range ovEntry.Evidence {
		if ev.N == 12 {
			hasOverlay12 = true
		}
	}
	if !hasOverlay12 {
		t.Fatalf("post-round overlay must keep evidence line N=12: %+v", ovEntry.Evidence)
	}

	// Drain via ReplayLiveDelta: must suppress k1, keep N=12 evidence, and clear AuthoritativeReadEpochs once quiescent.
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta post-round: %v", err)
	}
	gotPost := c.St.S.Entries[id]
	if ok, why := gotPost.Claims.ReadableFor(gotPost.Evidence); !ok {
		t.Fatalf("post-round primary Claims not readable: %s", why)
	}
	if len(gotPost.Claims.G) != 1 || gotPost.Claims.G[0].K.Sc[0].N != "bakehouse" {
		t.Fatalf("post-round stale fast event must not insert Pantry group; got %+v", gotPost.Claims.G)
	}
	hasPrimary12 := false
	for _, ev := range gotPost.Evidence {
		if ev.N == 12 {
			hasPrimary12 = true
		}
	}
	if !hasPrimary12 {
		t.Fatalf("post-round drain must keep evidence line N=12: %+v", gotPost.Evidence)
	}
	if len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("AuthoritativeReadEpochs must clear once quiescent, got %+v", c.St.S.AuthoritativeReadEpochs)
	}
	if c.St.S.ForgetEpoch != 1 {
		t.Fatalf("ForgetEpoch must remain monotonic (1), got %d", c.St.S.ForgetEpoch)
	}
	rawState, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawState), `"authoritative_read_epochs"`) {
		t.Fatalf("quiescent state.json must omit authoritative_read_epochs: %s", rawState)
	}

	// Case 3: A fresh fast event snapshotted AFTER Publish (BaseForgetEpoch == 1) is accepted normally.
	postSnap := c.snapshotForFast()
	if postSnap.ForgetEpoch != 1 {
		t.Fatalf("post-publish snapshot ForgetEpoch = %d, want 1", postSnap.ForgetEpoch)
	}
	evFresh := makeFastEvent("fast-after-publish", 13, scHerbBed, postSnap.ForgetEpoch)
	if _, _, err := c.St.LiveDelta().Append(evFresh); err != nil {
		t.Fatalf("Append evFresh: %v", err)
	}
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta evFresh: %v", err)
	}
	gotFresh := c.St.S.Entries[id]
	sawHerb := false
	for _, g := range gotFresh.Claims.G {
		if len(g.K.Sc) == 1 && g.K.Sc[0].N == "herbbed" {
			sawHerb = true
		}
	}
	if !sawHerb {
		t.Fatalf("fresh post-publish fast event (BaseForgetEpoch==1) must be accepted, got %+v", gotFresh.Claims.G)
	}
}

func TestClaimsOutOfDomainLegacyHostPreservesNilOnSeedAndProposal(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	// 1. Seed host with prior evidence and an out-of-domain legacy ValidTo date:
	//    prepareHostClaimsForMutation fails LegacyClaims (base==nil), so updateSeed must keep Claims==nil.
	seedHost := &entry.Entry{
		ID:      "e-seed-bad-legacy-date",
		Facet:   entry.Interaction,
		Grain:   entry.Class,
		Text:    "cover rose roots with straw mulch",
		Scopes:  []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}},
		ValidTo: "next-quarter",
		Status:  entry.Stable,
		Origin:  entry.Seed,
		Count:   2,
		Seed:    &entry.SeedInfo{Source: "persona", ID: "s-bad-date", Kind: "rule"},
		Evidence: []entry.Evidence{
			{Source: entry.SrcChat, Ref: "chats/garden-prior", Day: "2026-12-01", N: 1, Who: entry.WhoSelf, Role: "user"},
			{Source: "seed", Ref: "seed/persona/s-bad-date", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthUserConfirmedSeed},
		},
	}
	c.St.S.Entries[seedHost.ID] = seedHost
	scGlobal, _ := seedScopes("global")
	c.updateSeed(seedHost, SeedItem{
		ID:        "s-bad-date",
		Kind:      "rule",
		Text:      "cover rose roots with straw mulch before frost",
		Scope:     "global",
		Confirmed: "2026-12-06",
	}, scGlobal, nil, entry.SeedTrustUserConfirmed, "2026-12-06T09:00:00Z", "2026-12-06")
	if seedHost.Claims != nil {
		t.Fatalf("updateSeed on unfrozen host with out-of-domain legacy date must keep Claims==nil, got %+v", seedHost.Claims)
	}

	// 2. Proposal host with prior Count > 0 and an out-of-domain legacy ValidTo date:
	//    confirmation must also keep Claims==nil rather than creating a partial proposal-only store.
	propHost := &entry.Entry{
		ID:      "e-prop-bad-legacy-date",
		Facet:   entry.Persona,
		Grain:   entry.Class,
		Text:    "keep copper watering cans in the shed",
		Scopes:  []entry.Scope{{Kind: entry.ScopeGlobal}},
		ValidTo: "someday-later",
		Status:  entry.Candidate,
		Origin:  entry.Seed,
		Count:   2,
		Seed:    &entry.SeedInfo{Source: "persona", ID: "p-bad-date", Kind: "fact"},
	}
	c.St.S.Entries[propHost.ID] = propHost
	if err := c.applyHighLeverage(&store.Proposal{ID: "P-bad", Kind: "portrait_fact"}, Change{EntryID: propHost.ID}, "r-bad", false); err != nil {
		t.Fatalf("applyHighLeverage: %v", err)
	}
	if propHost.Claims != nil {
		t.Fatalf("proposal confirmation on unfrozen host with out-of-domain legacy date must keep Claims==nil, got %+v", propHost.Claims)
	}
}

func TestClaimsZeroHitForgetSourcesWithPendingLiveDeltaUsesTwoPhaseAndIdleSkipsWrite(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Now = func() time.Time { return time.Date(2026, 12, 7, 13, 0, 0, 0, time.UTC) }

	c.St.Lock()
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "ReadingRoom"}}
	libEntry := synthGardenObsEntry("shelve botanical atlases flat", "chats/library-keep-01", "2026-12-07", sc, false, nil)
	libID := c.Observe(libEntry, "r1")
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.St.Unlock()

	// Append an unrelated pending LiveDelta event for library so drainSeq > 0 during ForgetSources.
	pendingEvEntry := synthGardenObsEntry("shelve botanical atlases flat", "chats/library-keep-02", "2026-12-07", sc, false, nil)
	pendingEvEntry.ID = libID
	obs, rejected := buildClaimObservations(pendingEvEntry)
	if rejected || len(obs) != 1 {
		t.Fatalf("unexpected pending obs: len=%d rejected=%v", len(obs), rejected)
	}
	if _, _, err := c.St.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:            store.LiveDeltaFastObserve,
		At:              "2026-12-07T13:00:00Z",
		Day:             "2026-12-07",
		RunID:           "fast-unrelated",
		Entry:           pendingEvEntry,
		BaseForgetEpoch: 0,
		ClaimObs:        obs,
	}); err != nil {
		t.Fatalf("LiveDelta Append: %v", err)
	}

	// Under two-phase commit, a zero-hit ForgetSources pass with drained live-delta events (drainSeq > 0)
	// persists ForgetEpoch and ForgottenSources in Phase 1 (since Phase 1 does not hold fastMu) and clears
	// ForgottenSources in Phase 2 once quiescent while keeping ForgetEpoch monotonic.
	phase1SawForgotten := false
	c.BetweenCommitPhasesHook = func() {
		if raw, rerr := os.ReadFile(filepath.Join(c.St.Dir, "state.json")); rerr == nil {
			s := string(raw)
			phase1SawForgotten = strings.Contains(s, `"forgotten_sources"`) && strings.Contains(s, `"absent-orchard"`)
		}
	}
	removed, err := c.ForgetSources([]string{"absent-orchard"})
	if err != nil {
		t.Fatalf("ForgetSources(absent-orchard): %v", err)
	}
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}
	if !phase1SawForgotten {
		t.Fatal("zero-hit ForgetSources with drainSeq > 0 must persist forgotten_sources in Phase 1")
	}
	if c.St.S.ForgetEpoch != 1 || len(c.St.S.ForgottenSources) != 0 {
		t.Fatalf("zero-hit ForgetSources after Phase 2 want epoch=1 empty map, got epoch=%d map=%+v",
			c.St.S.ForgetEpoch, c.St.S.ForgottenSources)
	}
	if !c.St.S.Entries[libID].Claims.HasUnit("chats/library-keep-02") {
		t.Fatal("unrelated pending live-delta event should still be drained")
	}
	rawState, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawState), `"forgotten_sources"`) {
		t.Fatalf("state.json after Phase 2 must omit forgotten_sources: %s", rawState)
	}
	if !strings.Contains(string(rawState), `"forget_epoch": 1`) && !strings.Contains(string(rawState), `"forget_epoch":1`) {
		t.Fatalf("state.json after Phase 2 must keep monotonic forget_epoch=1: %s", rawState)
	}

	// Idle zero-hit ForgetSources with drainSeq == 0 and no pending events must skip disk writes entirely.
	c.BetweenCommitPhasesHook = nil
	savesBeforeIdle := c.St.StateSaveCount()
	if remIdle, err := c.ForgetSources([]string{"absent-again"}); err != nil || remIdle != 0 {
		t.Fatalf("idle zero-hit ForgetSources: removed=%d err=%v", remIdle, err)
	}
	if c.St.StateSaveCount() != savesBeforeIdle || c.St.S.ForgetEpoch != 1 {
		t.Fatalf("idle zero-hit ForgetSources should not write state.json or advance persisted epoch: saves %d->%d epoch=%d",
			savesBeforeIdle, c.St.StateSaveCount(), c.St.S.ForgetEpoch)
	}
}

func TestClaimsLiveDeltaClearEpochsDefersWhileFastMuHeld(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	c.St.Lock()
	c.St.S.ForgetEpoch = 1
	c.St.S.ForgottenSources = map[string]uint64{"orchard": 1}
	c.St.S.AuthoritativeReadEpochs = map[string]uint64{"chats/kitchen@2026-12-06": 1}
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	c.St.Unlock()

	// Hold fastMu to simulate an in-flight RunFast: ReplayLiveDelta must NOT clear either epoch table.
	c.fastMu.Lock()
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		c.fastMu.Unlock()
		t.Fatalf("ReplayLiveDelta while fastMu held: %v", err)
	}
	c.fastMu.Unlock()
	if c.St.S.ForgottenSources["orchard"] != 1 || c.St.S.AuthoritativeReadEpochs["chats/kitchen@2026-12-06"] != 1 {
		t.Fatalf("epoch tables must stay populated while fastMu is held, got forgotten=%+v auth=%+v",
			c.St.S.ForgottenSources, c.St.S.AuthoritativeReadEpochs)
	}

	// Once fastMu is released and no pending events exist, ReplayLiveDelta clears both tables cleanly.
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta after fastMu released: %v", err)
	}
	if len(c.St.S.ForgottenSources) != 0 || len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("epoch tables should clear once quiescent, got forgotten=%+v auth=%+v",
			c.St.S.ForgottenSources, c.St.S.AuthoritativeReadEpochs)
	}
	if c.St.S.ForgetEpoch != 1 {
		t.Fatalf("ForgetEpoch = %d, want 1", c.St.S.ForgetEpoch)
	}
}

func TestClaimsRoundCloseClearsAuthoritativeReadEpochsWithoutFastPath(t *testing.T) {
	// 1. Two consecutive daily rounds with fast-path capped (never reaching tryDrainFastRun)
	//    plus a no-model round: state.json must omit authoritative_read_epochs after each round,
	//    the table must never accumulate across rounds, and forget_epoch stays monotonic.
	t.Run("no_fast_path_clears_each_round_and_never_grows", func(t *testing.T) {
		c, _ := newCurator(t, &stub.Model{}, "shadow")
		c.Live = &Live{}
		c.St.Lock()
		c.St.S.FastSeen = map[string]int{
			"@reads@2026-11-03": fastMost,
			"@reads@2026-11-04": fastMost,
		}
		c.Publish()
		c.St.Unlock()

		if _, err := c.RunDaily(context.Background(), "2026-11-03", false); err != nil {
			t.Fatalf("RunDaily round 1: %v", err)
		}
		ep1 := c.St.S.ForgetEpoch
		if ep1 == 0 {
			t.Fatal("expected ForgetEpoch > 0 after daily round 1")
		}
		if len(c.St.S.AuthoritativeReadEpochs) != 0 {
			t.Fatalf("round 1 left AuthoritativeReadEpochs populated: %+v", c.St.S.AuthoritativeReadEpochs)
		}
		raw1, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw1), `"authoritative_read_epochs"`) {
			t.Fatalf("state.json after round 1 must omit authoritative_read_epochs")
		}

		if _, err := c.RunDaily(context.Background(), "2026-11-04", false); err != nil {
			t.Fatalf("RunDaily round 2: %v", err)
		}
		if c.St.S.ForgetEpoch <= ep1 {
			t.Fatalf("ForgetEpoch did not advance monotonically across rounds: round1=%d round2=%d", ep1, c.St.S.ForgetEpoch)
		}
		if len(c.St.S.AuthoritativeReadEpochs) != 0 {
			t.Fatalf("round 2 left AuthoritativeReadEpochs populated: %+v", c.St.S.AuthoritativeReadEpochs)
		}
		raw2, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw2), `"authoritative_read_epochs"`) {
			t.Fatalf("state.json after round 2 must omit authoritative_read_epochs")
		}

		// No-model round also clears any leftover authoritative_read_epochs entry.
		c.St.Lock()
		c.St.S.AuthoritativeReadEpochs = map[string]uint64{"chats/leftover@2026-11-02": c.St.S.ForgetEpoch}
		c.St.Unlock()
		c.Model = nil
		if _, err := c.RunDaily(context.Background(), "2026-11-05", false); err != nil {
			t.Fatalf("no-model RunDaily: %v", err)
		}
		if len(c.St.S.AuthoritativeReadEpochs) != 0 || len(c.St.S.ClaimsRereadBackups) != 0 {
			t.Fatalf("no-model RunDaily left maps populated: auth=%+v backups=%+v",
				c.St.S.AuthoritativeReadEpochs, c.St.S.ClaimsRereadBackups)
		}
		raw3, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw3), `"authoritative_read_epochs"`) || strings.Contains(string(raw3), `"claims_reread_backups"`) {
			t.Fatalf("state.json after no-model round must omit authoritative_read_epochs and claims_reread_backups")
		}
	})

	// 2. Contended round close: holding fastMu (in-flight RunFast) or having a newer
	//    pending live-delta event retains AuthoritativeReadEpochs across Save+Publish,
	//    and a subsequent quiescent drain clears it without regressing ForgetEpoch.
	t.Run("contended_fastMu_and_pending_event_retain_then_quiescent_drain_clears", func(t *testing.T) {
		c, _ := newCurator(t, &stub.Model{}, "shadow")
		c.Live = &Live{}
		c.St.Lock()
		c.Publish()
		c.St.Unlock()

		// Hold fastMu across a full RunDaily (verifies non-blocking TryLock never deadlocks
		// and retains AuthoritativeReadEpochs while fastMu is held).
		c.fastMu.Lock()
		_, err := c.RunDaily(context.Background(), "2026-11-03", false)
		c.fastMu.Unlock()
		if err != nil {
			t.Fatalf("RunDaily while fastMu held: %v", err)
		}
		epAfter := c.St.S.ForgetEpoch
		if epAfter == 0 || len(c.St.S.AuthoritativeReadEpochs) == 0 {
			t.Fatalf("contended RunDaily must retain AuthoritativeReadEpochs, got epoch=%d map=%+v",
				epAfter, c.St.S.AuthoritativeReadEpochs)
		}
		if snap := c.Live.Snapshot(); snap == nil || snap.State == nil || len(snap.State.AuthoritativeReadEpochs) == 0 {
			t.Fatalf("published snapshot missing retained AuthoritativeReadEpochs")
		}
		rawContended, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawContended), `"authoritative_read_epochs"`) {
			t.Fatal("contended RunDaily should persist authoritative_read_epochs for the in-flight fast pass")
		}

		// Subsequent quiescent drain clears the retained table while preserving ForgetEpoch.
		if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
			t.Fatalf("ReplayLiveDelta: %v", err)
		}
		if len(c.St.S.AuthoritativeReadEpochs) != 0 || c.St.S.ForgetEpoch != epAfter {
			t.Fatalf("quiescent drain should clear table and keep epoch=%d, got epoch=%d map=%+v",
				epAfter, c.St.S.ForgetEpoch, c.St.S.AuthoritativeReadEpochs)
		}

		// Pending live-delta event newer than drainedMaxSeq also causes Phase 2 to retain table.
		c.St.Lock()
		c.St.S.AuthoritativeReadEpochs = map[string]uint64{"chats/pending-guard@2026-11-03": epAfter}
		if _, _, err := c.St.LiveDelta().Append(store.LiveDeltaEvent{
			Kind:     store.LiveDeltaFastSeen,
			At:       "2026-11-03T23:59:00Z",
			Day:      "2026-11-03",
			RunID:    "fast-newer",
			FastSeen: map[string]int{"chats/pending-guard@2026-11-03": 5},
		}); err != nil {
			c.St.Unlock()
			t.Fatalf("LiveDelta Append: %v", err)
		}
		cleared := c.clearEpochsPhase2Locked(0)
		retained := len(c.St.S.AuthoritativeReadEpochs)
		c.St.Unlock()
		if cleared || retained == 0 {
			t.Fatalf("pending live-delta newer than drainedMaxSeq must retain table, got cleared=%v retained=%d", cleared, retained)
		}
		if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
			t.Fatalf("ReplayLiveDelta after pending event: %v", err)
		}
		if len(c.St.S.AuthoritativeReadEpochs) != 0 {
			t.Fatalf("quiescent drain after pending event did not clear table: %+v", c.St.S.AuthoritativeReadEpochs)
		}
	})

	// 3. Ordering between Phase 2 table clear and Publish: fastMu remains held from
	//    clear through SaveHotStateOnly + Publish so a RunFast starting after clear
	//    cannot snapshot a pre-Publish view.
	t.Run("fast_snapshot_after_clear_blocks_until_publish", func(t *testing.T) {
		c, _ := newCurator(t, &stub.Model{}, "shadow")
		c.Live = &Live{}
		c.St.Lock()
		if err := c.St.Save(); err != nil {
			c.St.Unlock()
			t.Fatal(err)
		}
		c.Publish()
		if snap := c.Live.Snapshot(); snap == nil || snap.State.ForgetEpoch != 0 {
			c.St.Unlock()
			t.Fatalf("initial published ForgetEpoch != 0: %+v", snap)
		}
		c.recordAuthoritativeReadEpochLocked("chats/kitchen-order", "2026-12-06", 0)
		c.St.Unlock()

		inPhase2Save := make(chan struct{})
		releasePhase2Save := make(chan struct{})
		c.Phase2SaveHook = func() error {
			close(inPhase2Save)
			<-releasePhase2Save
			return nil
		}

		replayDone := make(chan error, 1)
		go func() {
			_, rerr := c.ReplayLiveDelta(context.Background())
			replayDone <- rerr
		}()

		select {
		case <-inPhase2Save:
		case <-time.After(3 * time.Second):
			t.Fatal("Phase 2 save hook was not reached in time")
		}

		// While Phase 2 holds fastMu after clearing the table and before Publish,
		// a newly starting RunFast must block on fastMu until Publish finishes and see ForgetEpoch==1.
		started := make(chan struct{})
		gotEpoch := make(chan uint64, 1)
		go func() {
			close(started)
			c.fastMu.Lock()
			snap := c.snapshotForFast()
			c.fastMu.Unlock()
			gotEpoch <- snap.ForgetEpoch
		}()
		<-started
		select {
		case ep := <-gotEpoch:
			close(releasePhase2Save)
			<-replayDone
			t.Fatalf("concurrent RunFast snapshotted before Phase 2 Publish finished (got ForgetEpoch=%d)", ep)
		case <-time.After(25 * time.Millisecond):
		}

		close(releasePhase2Save)
		if rerr := <-replayDone; rerr != nil {
			t.Fatalf("ReplayLiveDelta: %v", rerr)
		}
		select {
		case ep := <-gotEpoch:
			if ep != 1 {
				t.Fatalf("RunFast after Phase 2 Publish saw stale ForgetEpoch=%d, want 1", ep)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for RunFast snapshot after Phase 2 Publish")
		}
	})
}

func TestClaimsForgetSourcesScrubsRereadBackupsAndMarkers(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	idKeep := c.Observe(synthGardenObsEntry("water citrus pots in winter sun", "chats/library-keep", "2026-12-06", sc, false, nil), "r1")
	c.Observe(synthGardenObsEntry("water citrus pots in winter sun", "chats/orchard-drop", "2026-12-06", sc, false, nil), "r2")

	// Seed paused reread state containing both the forgotten source (orchard) and surviving source (library).
	roundKey := claimsDailyRoundKey("2026-12-06", "daily/21", "rules/5", false)
	c.St.S.ClaimsReread = map[string][]string{
		roundKey: {"chats/library-keep@2026-12-06", "chats/orchard-drop@2026-12-06"},
	}
	c.St.S.ClaimsRereadBackups = map[string]map[string]map[string]*entry.Claims{
		roundKey: {
			"chats/orchard-drop@2026-12-06": {
				idKeep: entry.RestrictClaimsToUnitDay(c.St.S.Entries[idKeep].Claims, "chats/orchard-drop", "2026-12-06"),
			},
			"chats/library-keep@2026-12-06": {
				idKeep: c.St.S.Entries[idKeep].Claims.Clone(),
			},
		},
	}
	c.St.S.AuthoritativeReadEpochs = map[string]uint64{
		"chats/orchard-drop@2026-12-06": 1,
		"chats/library-keep@2026-12-06": 1,
	}
	c.St.Unlock()

	if _, err := c.Forget("orchard"); err != nil {
		t.Fatalf("Forget(orchard): %v", err)
	}
	for _, tok := range c.St.S.ClaimsReread[roundKey] {
		if strings.Contains(tok, "orchard") {
			t.Fatalf("ClaimsReread still contains forgotten source token: %+v", c.St.S.ClaimsReread)
		}
	}
	byTok := c.St.S.ClaimsRereadBackups[roundKey]
	if byTok["chats/orchard-drop@2026-12-06"] != nil {
		t.Fatalf("ClaimsRereadBackups still contains forgotten unit key: %+v", byTok)
	}
	libBackup := byTok["chats/library-keep@2026-12-06"][idKeep]
	if libBackup == nil || !libBackup.HasUnit("chats/library-keep") || libBackup.HasUnit("chats/orchard-drop") {
		t.Fatalf("surviving backup should keep library and drop orchard, got %+v", libBackup)
	}
	rawState, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawState), "orchard-drop") {
		t.Fatalf("forgotten source leaked into state.json: %s", rawState)
	}

	// Even if a resumed pass hits partial refusal and runs RestorePartialRefusal on either unit,
	// no forgotten orchard claims may return.
	c.St.Lock()
	c.beginDailyClaimsReread("2026-12-06", "daily/21", "rules/5", "daily-post-forget")
	c.finishUnitClaimsReread("chats/orchard-drop", "2026-12-06", true)
	c.finishUnitClaimsReread("chats/library-keep", "2026-12-06", true)
	c.finishClaimsReread()
	if c.St.S.Entries[idKeep].Claims.HasUnit("chats/orchard-drop") {
		c.St.Unlock()
		t.Fatalf("RestorePartialRefusal resurrected forgotten orchard unit: %+v", c.St.S.Entries[idKeep].Claims)
	}
	c.St.Unlock()
}

func TestClaimsPartialRefusalRestoresPriorRoundAuthoritativeEpoch(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	day := "2026-12-06"
	unitRef := "chats/kitchen-two-round"
	tok := claimRereadToken(unitRef, day)
	text := "let sourdough starter peak before mixing dough"
	scBakehouse := []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakehouse"}}
	scPantry := []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}

	// Publish initial snapshot (ForgetEpoch == 0) before the first pass.
	c.St.Lock()
	c.Publish()
	c.St.Unlock()

	// Build an in-flight fast event snapshotted before the first pass (BaseForgetEpoch == 0, scope=Pantry).
	staleEvEntry := synthGardenObsEntry(text, unitRef, day, scPantry, false, nil)
	staleEvEntry.Evidence[0].N = 9
	staleEvEntry.ID = EntryID(staleEvEntry.Facet, staleEvEntry.Grain, staleEvEntry.Text, staleEvEntry.Person)
	staleObs, rejected := buildClaimObservations(staleEvEntry)
	if rejected || len(staleObs) != 1 {
		t.Fatalf("buildClaimObservations: len=%d rejected=%v", len(staleObs), rejected)
	}
	staleEv := store.LiveDeltaEvent{
		Kind:            store.LiveDeltaFastObserve,
		At:              "2026-12-06T22:00:00Z",
		Day:             day,
		RunID:           "fast-before-round1",
		Entry:           staleEvEntry,
		BaseForgetEpoch: 0,
		ClaimObs:        staleObs,
	}

	// First pass records AuthoritativeReadEpochs[tok] = 1 (retained because fastMu is held by in-flight RunFast).
	c.St.Lock()
	c.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-r1")
	c.forgetClaimsForUnitDayOnce(unitRef, day)
	id := c.Observe(synthGardenObsEntry(text, unitRef, day, scBakehouse, false, nil), "daily-r1")
	c.finishUnitClaimsReread(unitRef, day, false)
	c.finishClaimsReread()
	if got := c.St.S.AuthoritativeReadEpochs[tok]; got != 1 {
		c.St.Unlock()
		t.Fatalf("first pass AuthoritativeReadEpochs[%s] = %d, want 1", tok, got)
	}

	// Second pass (forced rerun) advances AuthoritativeReadEpochs[tok] to 2, then hits partial refusal.
	// Undoing the second pass MUST restore the first pass's epoch (1), NOT delete the token!
	c.St.S.ForceReruns = []string{day}
	c.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-r2")
	c.forgetClaimsForUnitDayOnce(unitRef, day)
	if got := c.St.S.AuthoritativeReadEpochs[tok]; got != 2 {
		c.St.Unlock()
		t.Fatalf("second pass AuthoritativeReadEpochs[%s] = %d, want 2", tok, got)
	}
	c.finishUnitClaimsReread(unitRef, day, true)
	c.finishClaimsReread()
	if got := c.St.S.AuthoritativeReadEpochs[tok]; got != 1 {
		c.St.Unlock()
		t.Fatalf("undoing second pass must restore first pass epoch=1 (not delete), got %d", got)
	}
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	c.St.Unlock()

	// The pre-pass fast event (BaseForgetEpoch == 0) now arrives and drains:
	// restored epoch 1 > 0 MUST still block stale Pantry while retaining its evidence row.
	if _, _, err := c.St.LiveDelta().Append(staleEv); err != nil {
		t.Fatalf("LiveDelta Append: %v", err)
	}
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta: %v", err)
	}
	got := c.St.S.Entries[id]
	if len(got.Claims.G) != 1 || got.Claims.G[0].K.Sc[0].N != "bakehouse" {
		t.Fatalf("pre-pass fast event leaked past pass partial-refusal undo: %+v", got.Claims.G)
	}
	if ok, why := got.Claims.ReadableFor(got.Evidence); !ok {
		t.Fatalf("Claims not readable after stale fast event: %s", why)
	}
}

func TestClaimsZeroHitForgetSourcesPersistsEpochWhenFastInFlightSurvivesRestart(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	dir := c.St.Dir
	c.Live = &Live{}
	c.Now = func() time.Time { return time.Date(2026, 12, 7, 14, 0, 0, 0, time.UTC) }

	// Seed primary state with library ONLY (zero orchard entries -> zero-hit ForgetSources).
	c.St.Lock()
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "ReadingRoom"}}
	c.Observe(synthGardenObsEntry("shelve seed catalogs by year", "chats/library-only", "2026-12-07", sc, false, nil), "r1")
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	c.St.Unlock()

	// Build a fast-path event from an in-flight RunFast snapshotted at ForgetEpoch == 0.
	orchardEntry := synthGardenObsEntry("graft orchard apple scions in spring", "chats/orchard-inflight", "2026-12-07", sc, false, nil)
	orchardID := EntryID(orchardEntry.Facet, orchardEntry.Grain, orchardEntry.Text, orchardEntry.Person)
	orchardEntry.ID = orchardID
	orchardObs, rejected := buildClaimObservations(orchardEntry)
	if rejected || len(orchardObs) != 1 {
		t.Fatalf("buildClaimObservations: len=%d rejected=%v", len(orchardObs), rejected)
	}

	// Hold fastMu to simulate an in-flight RunFast during a zero-hit ForgetSources(["orchard"]).
	c.fastMu.Lock()
	removed, err := c.ForgetSources([]string{"orchard"})
	if err != nil {
		c.fastMu.Unlock()
		t.Fatalf("ForgetSources(orchard): %v", err)
	}
	if removed != 0 {
		c.fastMu.Unlock()
		t.Fatalf("removed = %d, want 0", removed)
	}
	// Because fastMu was held (in-flight RunFast), ForgottenSources MUST be persisted to disk!
	if c.St.S.ForgetEpoch != 1 || c.St.S.ForgottenSources["orchard"] != 1 {
		c.fastMu.Unlock()
		t.Fatalf("contended zero-hit ForgetSources must persist ForgottenSources, got epoch=%d map=%+v",
			c.St.S.ForgetEpoch, c.St.S.ForgottenSources)
	}
	// In-flight RunFast finishes appending its stale orchard event and releases fastMu,
	// then the process crashes BEFORE tryDrainFastRun runs.
	if _, _, err := c.St.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:            store.LiveDeltaFastObserve,
		At:              "2026-12-07T14:00:00Z",
		Day:             "2026-12-07",
		RunID:           "fast-crash-before-drain",
		Entry:           orchardEntry,
		BaseForgetEpoch: 0,
		ClaimObs:        orchardObs,
	}); err != nil {
		c.fastMu.Unlock()
		t.Fatalf("LiveDelta Append: %v", err)
	}
	c.fastMu.Unlock()

	// Simulate process restart: fresh store + fresh Curator with empty in-memory maps.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open after crash: %v", err)
	}
	c2 := &Curator{St: st2, Model: &stub.Model{}, Live: &Live{}, Now: c.Now}
	if _, err := c2.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("restart ReplayLiveDelta: %v", err)
	}
	if c2.St.S.Entries[orchardID] != nil {
		t.Fatalf("forgotten orchard entry resurrected after crash+restart: %+v", c2.St.S.Entries[orchardID])
	}
	if len(c2.St.S.ForgottenSources) != 0 {
		t.Fatalf("ForgottenSources should clear once quiescent after restart drain, got %+v", c2.St.S.ForgottenSources)
	}
	if c2.St.S.ForgetEpoch != 1 {
		t.Fatalf("ForgetEpoch = %d, want 1", c2.St.S.ForgetEpoch)
	}
}

type coldSegSnapshot struct {
	file    string
	size    int64
	modTime time.Time
	raw     []byte
}

func snapshotColdSegments(t *testing.T, dir string, man *store.ColdManifest) []coldSegSnapshot {
	t.Helper()
	if man == nil {
		t.Fatal("expected non-nil ColdManifest")
	}
	out := make([]coldSegSnapshot, 0, len(man.Segments))
	for _, seg := range man.Segments {
		p := filepath.Join(dir, store.ColdDirName, seg.File)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat cold segment %s: %v", seg.File, err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read cold segment %s: %v", seg.File, err)
		}
		out = append(out, coldSegSnapshot{
			file:    seg.File,
			size:    fi.Size(),
			modTime: fi.ModTime(),
			raw:     raw,
		})
	}
	return out
}

func assertColdSegmentsUnchanged(t *testing.T, dir string, beforeMan *store.ColdManifest, before []coldSegSnapshot, afterMan *store.ColdManifest) {
	t.Helper()
	if afterMan == nil {
		t.Fatal("ColdManifest became nil after Phase 2")
	}
	if afterMan.Generation != beforeMan.Generation {
		t.Fatalf("cold manifest generation changed during Phase 2: before=%d after=%d", beforeMan.Generation, afterMan.Generation)
	}
	if len(afterMan.Segments) != len(before) {
		t.Fatalf("cold segment count changed during Phase 2: before=%d after=%d", len(before), len(afterMan.Segments))
	}
	for i, prev := range before {
		seg := afterMan.Segments[i]
		if seg.File != prev.file {
			t.Fatalf("cold segment[%d] file changed: before=%s after=%s", i, prev.file, seg.File)
		}
		p := filepath.Join(dir, store.ColdDirName, seg.File)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat cold segment %s after Phase 2: %v", seg.File, err)
		}
		if fi.Size() != prev.size || !fi.ModTime().Equal(prev.modTime) {
			t.Fatalf("cold segment %s modified in Phase 2: size %d->%d mtime %v->%v",
				seg.File, prev.size, fi.Size(), prev.modTime, fi.ModTime())
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read cold segment %s after Phase 2: %v", seg.File, err)
		}
		if !bytes.Equal(raw, prev.raw) {
			t.Fatalf("cold segment %s bytes changed during Phase 2", seg.File)
		}
	}
}

func TestClaimsTwoPhaseColdTierDailyClearsTablesWithoutSecondRetier(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}

	// Seed a hot Stable entry and an old Dormant entry so cold/ segments exist before the round.
	hotSeed := coldLiveDeltaEntry("keep garden tools dry after rain", entry.Stable, "2026-11-01", "chats/library-hot")
	coldSeed := coldLiveDeltaEntry("oil pruning shears every autumn", entry.Dormant, "2026-08-15", "chats/library-cold")
	c.St.Lock()
	c.St.S.ActiveDays = []string{"2026-08-15", "2026-11-01"}
	c.St.S.Entries[hotSeed.ID] = hotSeed
	c.St.S.Entries[coldSeed.ID] = coldSeed
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	if err := c.St.Retier("2026-11-01"); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	if !c.St.HasColdTier() || c.St.ColdLoaded() || c.St.S.Entries[coldSeed.ID] != nil {
		c.St.Unlock()
		t.Fatalf("expected unloaded cold tier with dormant entry moved cold: hasCold=%v loaded=%v",
			c.St.HasColdTier(), c.St.ColdLoaded())
	}
	c.Publish()
	c.St.Unlock()

	var (
		hookRan           bool
		coldLoadedBetween bool
		phase1HadAuth     bool
		retiersBeforeP2   int64
		savesBeforeP2     int64
		manBeforeP2       *store.ColdManifest
		segsBeforeP2      []coldSegSnapshot
	)
	c.BetweenCommitPhasesHook = func() {
		hookRan = true
		coldLoadedBetween = c.St.ColdLoaded()
		retiersBeforeP2 = c.St.RetierCount()
		savesBeforeP2 = c.St.StateSaveCount()
		manBeforeP2 = c.St.ColdManifest()
		segsBeforeP2 = snapshotColdSegments(t, c.St.Dir, manBeforeP2)
		if raw, rerr := os.ReadFile(filepath.Join(c.St.Dir, "state.json")); rerr == nil {
			phase1HadAuth = strings.Contains(string(raw), `"authoritative_read_epochs"`)
		}
	}

	if _, err := c.RunDaily(context.Background(), "2026-11-03", false); err != nil {
		t.Fatalf("RunDaily on cold-tier store: %v", err)
	}
	if !hookRan {
		t.Fatal("BetweenCommitPhasesHook did not run")
	}
	if coldLoadedBetween {
		t.Fatal("expected cold tier unloaded between Phase 1 and Phase 2")
	}
	if !phase1HadAuth {
		t.Fatal("expected Phase 1 state.json to persist authoritative_read_epochs before Phase 2")
	}
	if c.St.RetierCount() != retiersBeforeP2 {
		t.Fatalf("Phase 2 triggered cold re-tier: before=%d after=%d", retiersBeforeP2, c.St.RetierCount())
	}
	if c.St.StateSaveCount() != savesBeforeP2+1 {
		t.Fatalf("Phase 2 state save count = %d, want %d (exactly one hot-only write)", c.St.StateSaveCount(), savesBeforeP2+1)
	}
	assertColdSegmentsUnchanged(t, c.St.Dir, manBeforeP2, segsBeforeP2, c.St.ColdManifest())

	rawAfter, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAfter), `"authoritative_read_epochs"`) ||
		strings.Contains(string(rawAfter), `"claims_reread_backups"`) ||
		strings.Contains(string(rawAfter), `"forgotten_sources"`) {
		t.Fatalf("state.json after cold-tier daily round still contains epoch or backup tables")
	}
	if strings.Contains(string(rawAfter), coldSeed.ID) {
		t.Fatalf("state.json after Phase 2 must not contain cold entry ID %s", coldSeed.ID)
	}
	if !strings.Contains(string(rawAfter), hotSeed.ID) {
		t.Fatalf("state.json after Phase 2 missing hot entry ID %s", hotSeed.ID)
	}

	// Hot/cold partition must stay intact when loaded back.
	full, err := store.Load(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatalf("store.Load after two-phase commit: %v", err)
	}
	if full.Entries[hotSeed.ID] == nil || full.Entries[coldSeed.ID] == nil {
		t.Fatalf("hot/cold partition lost seeded entries: hot=%v cold=%v",
			full.Entries[hotSeed.ID] != nil, full.Entries[coldSeed.ID] != nil)
	}

	// Guard check: while cold tier is loaded (AcquireCold held), SaveHotStateOnly refuses to write
	// and Phase 2 leaves epoch tables intact until cold is released and unloaded.
	c.St.Lock()
	relCold, cerr := c.St.AcquireCold()
	if cerr != nil {
		c.St.Unlock()
		t.Fatalf("AcquireCold: %v", cerr)
	}
	c.St.S.AuthoritativeReadEpochs = map[string]uint64{"chats/held-cold@2026-11-03": c.St.S.ForgetEpoch}
	saved, serr := c.St.SaveHotStateOnly()
	if serr != nil || saved {
		relCold()
		c.St.Unlock()
		t.Fatalf("SaveHotStateOnly with loaded cold tier returned saved=%v err=%v, want false,nil", saved, serr)
	}
	if c.clearEpochsPhase2Locked(0) {
		relCold()
		c.St.Unlock()
		t.Fatal("Phase 2 must skip when cold tier is loaded")
	}
	if len(c.St.S.AuthoritativeReadEpochs) == 0 {
		relCold()
		c.St.Unlock()
		t.Fatal("Phase 2 cleared AuthoritativeReadEpochs even though cold tier was loaded")
	}
	relCold()
	c.St.Unlock()

	// Next quiescent commit (cold unloaded by relCold) clears the retained table cleanly.
	if committed, err := c.TryDrainLiveDelta(); err != nil || !committed {
		t.Fatalf("TryDrainLiveDelta after releasing cold: committed=%v err=%v", committed, err)
	}
	if len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("AuthoritativeReadEpochs not cleared after cold release: %+v", c.St.S.AuthoritativeReadEpochs)
	}
}

func TestClaimsTwoPhaseFastPathRunsConcurrentlyDuringColdRetier(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	dailyDay := "2026-12-05"
	fastDay := "2026-12-06"
	now := time.Date(2026, 12, 6, 15, 0, 0, 0, time.UTC)
	dailyText := "label every glass spice jar with roast month"
	fastText := "always check every seed tray for mould before sowing the next batch"

	src, _ := makeV07PR4Fixture(t,
		v07PR4ChatSpec{
			ID:   "lark-pantry",
			Name: "Pantry Log",
			Day:  dailyDay,
			Lines: []string{
				"- 09:00 Assistant: Should I store the cumin jars now?",
				"- 09:01 " + norm.Me + ": Label every glass spice jar with the roast month first.",
			},
		},
		v07PR4ChatSpec{
			ID:   "persona-greenhouse",
			Name: "Greenhouse Assistant",
			Day:  fastDay,
			Lines: []string{
				"- 10:00 Assistant: Should I sow the next batch now?",
				"- 10:01 " + norm.Me + ": Mouldy trays again? Always check every seed tray for mould before sowing the next batch.",
			},
		},
	)

	mock := &v07PR4MockModel{
		dailyHandler: func(req model.Request) (model.Response, error) {
			if strings.Contains(req.User, "persona-greenhouse") {
				out := map[string]any{
					"observations": []map[string]any{{
						"facet":      "interaction",
						"type":       "correction",
						"text":       fastText,
						"situation":  "Before sowing the next seed batch",
						"choice":     fastText,
						"domain":     "work",
						"durable":    true,
						"authority":  "direct_self_correction",
						"confidence": "high",
						"impact":     map[string]any{"moment": "every_turn", "action": "inspect each tray for mould ahead of sowing"},
						"evidence":   []map[string]any{{"n": 4, "quote": "Always check every seed tray for mould before sowing the next batch."}},
					}},
				}
				b, _ := json.Marshal(out)
				return model.Response{Text: string(b)}, nil
			}
			out := map[string]any{
				"observations": []map[string]any{{
					"facet":      "interaction",
					"type":       "rule",
					"text":       dailyText,
					"situation":  "Storing spice jars in the pantry",
					"choice":     dailyText,
					"domain":     "work",
					"authority":  "direct_self_preference",
					"confidence": "high",
					"impact":     map[string]any{"moment": "every_turn", "action": "mark each spice bottle with its roasting month"},
					"evidence":   []map[string]any{{"n": 4, "quote": "Label every glass spice jar with the roast month first."}},
				}},
			}
			b, _ := json.Marshal(out)
			return model.Response{Text: string(b)}, nil
		},
	}

	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	coldSeed := coldLiveDeltaEntry("store dry bulbs in paper sacks", entry.Dormant, "2026-09-01", "chats/shed-old")
	st.Lock()
	st.S.ActiveDays = []string{"2026-09-01", dailyDay}
	st.S.Entries[coldSeed.ID] = coldSeed
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	if err := st.Retier(dailyDay); err != nil {
		st.Unlock()
		t.Fatal(err)
	}
	st.Unlock()

	cfg := Defaults()
	cfg.Language = "en"
	cfg.AdmitAllBelowTokens = 100000
	cfg.BackfillDays = 0
	c := &Curator{
		Src:   src,
		Model: mock,
		St:    st,
		Cfg:   cfg,
		Loc:   time.UTC,
		Now:   func() time.Time { return now },
		Live:  &Live{},
	}
	st.Lock()
	c.Publish()
	st.Unlock()

	inRetier := make(chan struct{})
	releaseRetier := make(chan struct{})
	var (
		retierOnce            sync.Once
		betweenPhasesRan      atomic.Bool
		betweenPhasesAtRetier atomic.Bool
	)
	c.BetweenCommitPhasesHook = func() {
		betweenPhasesRan.Store(true)
	}
	st.ColdRetierHook = func() {
		retierOnce.Do(func() {
			betweenPhasesAtRetier.Store(betweenPhasesRan.Load())
			close(inRetier)
			<-releaseRetier
		})
	}

	dailyDone := make(chan error, 1)
	go func() {
		_, rerr := c.RunDaily(context.Background(), dailyDay, false)
		dailyDone <- rerr
	}()

	select {
	case <-inRetier:
	case <-time.After(5 * time.Second):
		t.Fatal("RunDaily did not enter Phase 1 cold-tier retier in time")
	}

	// While Phase 1's cold-tier retier is paused, RunFast MUST acquire fastMu and complete
	// its pass (up through LiveDelta append) without waiting for releaseRetier!
	type fastRes struct {
		n   int
		err error
	}
	fastDone := make(chan fastRes, 1)
	go func() {
		n, ferr := c.RunFast(context.Background())
		fastDone <- fastRes{n: n, err: ferr}
	}()

	select {
	case res := <-fastDone:
		if res.err != nil || res.n != 1 {
			close(releaseRetier)
			<-dailyDone
			t.Fatalf("RunFast during paused cold retier failed: n=%d err=%v", res.n, res.err)
		}
	case <-time.After(3 * time.Second):
		close(releaseRetier)
		<-dailyDone
		t.Fatal("RunFast blocked behind Phase 1 cold-tier retier instead of acquiring fastMu immediately")
	}

	close(releaseRetier)
	select {
	case derr := <-dailyDone:
		if derr != nil {
			t.Fatalf("RunDaily after retier release: %v", derr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RunDaily timed out after releasing retier")
	}
	if betweenPhasesAtRetier.Load() {
		t.Fatal("BetweenCommitPhasesHook had already run before ColdRetierHook paused Phase 1")
	}
	if !betweenPhasesRan.Load() {
		t.Fatal("BetweenCommitPhasesHook did not run after Phase 1 cold-tier retier finished")
	}

	// Next commit drains the fast-path event and clears the epoch table.
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta: %v", err)
	}
	fastID := EntryID(entry.Interaction, entry.Action, fastText, "")
	if c.St.S.Entries[fastID] == nil {
		t.Fatalf("fast-path entry missing after ReplayLiveDelta")
	}
	if len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("AuthoritativeReadEpochs not cleared after replay: %+v", c.St.S.AuthoritativeReadEpochs)
	}
}

func TestClaimsTwoPhaseFastInFlightThroughPhase2CommitsAndClearsOnNextCommit(t *testing.T) {
	t.Run("fast_holds_fastMu_across_phase2_then_commits_and_clears", func(t *testing.T) {
		t.Setenv("ENKEEP_COLD_TIER", "on")
		dailyDay := "2026-12-05"
		fastDay := "2026-12-06"
		now := time.Date(2026, 12, 6, 16, 0, 0, 0, time.UTC)
		dailyText := "rinse clay pots before repotting herbs"
		fastText := "always check every seed tray for mould before sowing the next batch"

		src, _ := makeV07PR4Fixture(t,
			v07PR4ChatSpec{
				ID:   "lark-pantry",
				Name: "Pantry Log",
				Day:  dailyDay,
				Lines: []string{
					"- 09:00 Assistant: Ready to repot basil?",
					"- 09:01 " + norm.Me + ": Rinse clay pots before repotting herbs.",
				},
			},
			v07PR4ChatSpec{
				ID:   "persona-garden",
				Name: "Garden Assistant",
				Day:  fastDay,
				Lines: []string{
					"- 10:00 Assistant: Should I sow the next batch now?",
					"- 10:01 " + norm.Me + ": Mouldy trays again? Always check every seed tray for mould before sowing the next batch.",
				},
			},
		)

		fastEnteredModel := make(chan struct{})
		releaseFastModel := make(chan struct{})
		var fastOnce sync.Once
		mock := &v07PR4MockModel{
			dailyHandler: func(req model.Request) (model.Response, error) {
				if strings.Contains(req.User, "persona-garden") {
					fastOnce.Do(func() { close(fastEnteredModel) })
					<-releaseFastModel
					out := map[string]any{
						"observations": []map[string]any{{
							"facet":      "interaction",
							"type":       "correction",
							"text":       fastText,
							"situation":  "Before sowing the next seed batch",
							"choice":     fastText,
							"domain":     "work",
							"durable":    true,
							"authority":  "direct_self_correction",
							"confidence": "high",
							"impact":     map[string]any{"moment": "every_turn", "action": "inspect each tray for mould ahead of sowing"},
							"evidence":   []map[string]any{{"n": 4, "quote": "Always check every seed tray for mould before sowing the next batch."}},
						}},
					}
					b, _ := json.Marshal(out)
					return model.Response{Text: string(b)}, nil
				}
				out := map[string]any{
					"observations": []map[string]any{{
						"facet":      "interaction",
						"type":       "rule",
						"text":       dailyText,
						"situation":  "Repotting kitchen herbs",
						"choice":     dailyText,
						"domain":     "work",
						"authority":  "direct_self_preference",
						"confidence": "high",
						"impact":     map[string]any{"moment": "every_turn", "action": "wash terracotta containers ahead of herb planting"},
						"evidence":   []map[string]any{{"n": 4, "quote": "Rinse clay pots before repotting herbs."}},
					}},
				}
				b, _ := json.Marshal(out)
				return model.Response{Text: string(b)}, nil
			},
		}

		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		coldSeed := coldLiveDeltaEntry("store rake handles upright", entry.Dormant, "2026-09-01", "chats/shed-old")
		st.Lock()
		st.S.ActiveDays = []string{"2026-09-01", dailyDay}
		st.S.Entries[coldSeed.ID] = coldSeed
		if err := st.Save(); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		if err := st.Retier(dailyDay); err != nil {
			st.Unlock()
			t.Fatal(err)
		}
		st.Unlock()

		cfg := Defaults()
		cfg.Language = "en"
		cfg.AdmitAllBelowTokens = 100000
		cfg.BackfillDays = 0
		c := &Curator{
			Src:   src,
			Model: mock,
			St:    st,
			Cfg:   cfg,
			Loc:   time.UTC,
			Now:   func() time.Time { return now },
			Live:  &Live{},
		}
		st.Lock()
		c.Publish()
		st.Unlock()

		// During Phase 1 cold-tier retier, launch RunFast so it acquires fastMu and pauses inside
		// its model call while Phase 1 finishes and Phase 2 attempts TryLock(fastMu).
		type fastRes struct {
			n   int
			err error
		}
		fastDone := make(chan fastRes, 1)
		var (
			retierOnce  sync.Once
			fastStarted atomic.Bool
			releaseOnce sync.Once
		)
		releaseFast := func() {
			releaseOnce.Do(func() { close(releaseFastModel) })
		}
		defer func() {
			releaseFast()
			if fastStarted.Load() {
				select {
				case <-fastDone:
				case <-time.After(5 * time.Second):
				}
			}
		}()
		st.ColdRetierHook = func() {
			retierOnce.Do(func() {
				fastStarted.Store(true)
				go func() {
					n, ferr := c.RunFast(context.Background())
					fastDone <- fastRes{n: n, err: ferr}
				}()
				<-fastEnteredModel
			})
		}

		if _, err := c.RunDaily(context.Background(), dailyDay, false); err != nil {
			t.Fatalf("RunDaily: %v", err)
		}
		// Phase 2 TryLock failed because RunFast held fastMu -> table MUST remain on disk!
		rawContended, err := os.ReadFile(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawContended), `"authoritative_read_epochs"`) {
			t.Fatal("Phase 2 should have retained authoritative_read_epochs while RunFast held fastMu")
		}

		// Release RunFast: it appends its observation, releases fastMu, and its tryDrainFastRun
		// commits the fast write + clears the epoch table via Phase 2.
		releaseFast()
		select {
		case res := <-fastDone:
			fastStarted.Store(false)
			if res.err != nil || res.n != 1 {
				t.Fatalf("RunFast after release: n=%d err=%v", res.n, res.err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("RunFast timed out after release")
		}

		fastID := EntryID(entry.Interaction, entry.Action, fastText, "")
		eFast := c.St.S.Entries[fastID]
		if eFast == nil || eFast.Claims == nil || len(eFast.Claims.G) == 0 {
			t.Fatalf("fast-path entry or claim observation missing after commit: %+v", eFast)
		}
		if ok, why := eFast.Claims.ReadableFor(eFast.Evidence); !ok {
			t.Fatalf("fast-path entry Claims not readable: %s", why)
		}
		rawAfter, err := os.ReadFile(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(rawAfter), `"authoritative_read_epochs"`) {
			t.Fatal("state.json still contains authoritative_read_epochs after fast commit cleared it")
		}
	})

	t.Run("post_phase1_snapshot_same_unit_day_inserts_observation_and_clears", func(t *testing.T) {
		c, _ := newCurator(t, &stub.Model{}, "shadow")
		c.Live = &Live{}
		day := "2026-12-06"
		unitRef := "chats/library-post-p1"
		text := "dry wooden spoons upright in ceramic crocks"
		scDaily := []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}
		scFast := []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakery"}}

		c.St.Lock()
		c.Publish()
		c.St.Unlock()

		var (
			fastEntryID string
			hookErr     error
		)
		// Between Phase 1 Publish and Phase 2 TryLock, simulate a fast pass that snapshotted
		// the Phase 1 published view (BaseForgetEpoch == roundEpoch) for the SAME (unit, day).
		c.BetweenCommitPhasesHook = func() {
			snap := c.snapshotForFast()
			fe := synthGardenObsEntry(text, unitRef, day, scFast, false, nil)
			fe.Evidence[0].N = 12
			fe.ID = EntryID(fe.Facet, fe.Grain, fe.Text, fe.Person)
			fastEntryID = fe.ID
			obs, rej := buildClaimObservations(fe)
			if rej || len(obs) != 1 {
				hookErr = fmt.Errorf("buildClaimObservations: len=%d rej=%v", len(obs), rej)
				return
			}
			_, _, hookErr = c.St.LiveDelta().Append(store.LiveDeltaEvent{
				Kind:            store.LiveDeltaFastObserve,
				At:              "2026-12-06T22:10:00Z",
				Day:             day,
				RunID:           "fast-post-phase1",
				Entry:           fe,
				BaseForgetEpoch: snap.ForgetEpoch,
				ClaimObs:        obs,
			})
		}

		c.runMu.Lock()
		c.St.Lock()
		c.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-p1")
		c.forgetClaimsForUnitDayOnce(unitRef, day)
		c.Observe(synthGardenObsEntry(text, unitRef, day, scDaily, false, nil), "daily-p1")
		c.finishUnitClaimsReread(unitRef, day, false)
		c.finishClaimsReread()
		err := c.DrainAndCommitLiveDeltaLocked(0)
		c.St.Unlock()
		c.runMu.Unlock()
		if err != nil {
			t.Fatalf("DrainAndCommitLiveDeltaLocked: %v", err)
		}
		if hookErr != nil {
			t.Fatalf("BetweenCommitPhasesHook: %v", hookErr)
		}
		c.BetweenCommitPhasesHook = nil

		// Phase 2 saw latestSeq > drainSeq so table remained until the pending fast event drained.
		if len(c.St.S.AuthoritativeReadEpochs) == 0 {
			t.Fatal("Phase 2 must retain AuthoritativeReadEpochs when an undrained fast event arrived before TryLock")
		}
		if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
			t.Fatalf("ReplayLiveDelta: %v", err)
		}
		got := c.St.S.Entries[fastEntryID]
		if got == nil || got.Claims == nil || len(got.Claims.G) != 2 {
			t.Fatalf("post-Phase-1 fast observation (BaseForgetEpoch==roundEpoch) was not inserted normally: %+v", got)
		}
		if len(c.St.S.AuthoritativeReadEpochs) != 0 {
			t.Fatalf("AuthoritativeReadEpochs not cleared after draining post-Phase-1 event: %+v", c.St.S.AuthoritativeReadEpochs)
		}
	})
}

func TestClaimsTwoPhaseContendedTryLockAndPendingEventRetainThenClear(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	c.St.Lock()
	c.Publish()
	c.St.Unlock()

	// 1. Contended fastMu during Phase 2: table stays on disk and clears on a zero-event TryDrainLiveDelta.
	c.fastMu.Lock()
	_, err := c.RunDaily(context.Background(), "2026-11-03", false)
	c.fastMu.Unlock()
	if err != nil {
		t.Fatalf("RunDaily with fastMu held: %v", err)
	}
	if len(c.St.S.AuthoritativeReadEpochs) == 0 {
		t.Fatal("expected AuthoritativeReadEpochs retained while fastMu was held")
	}
	committed, err := c.TryDrainLiveDelta()
	if err != nil || !committed {
		t.Fatalf("TryDrainLiveDelta on persisted table (drainSeq==0): committed=%v err=%v", committed, err)
	}
	if len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("TryDrainLiveDelta did not clear persisted AuthoritativeReadEpochs: %+v", c.St.S.AuthoritativeReadEpochs)
	}

	// 2. Newer pending live-delta event between Phase 1 and Phase 2: Phase 2 retains table; next commit clears.
	var appendErr error
	c.BetweenCommitPhasesHook = func() {
		_, _, appendErr = c.St.LiveDelta().Append(store.LiveDeltaEvent{
			Kind:     store.LiveDeltaFastSeen,
			At:       "2026-11-04T23:59:00Z",
			Day:      "2026-11-04",
			RunID:    "fast-between-phases",
			FastSeen: map[string]int{"chats/between@2026-11-04": 3},
		})
	}
	if _, err := c.RunDaily(context.Background(), "2026-11-04", false); err != nil {
		t.Fatalf("RunDaily round 2: %v", err)
	}
	c.BetweenCommitPhasesHook = nil
	if appendErr != nil {
		t.Fatalf("LiveDelta Append in hook: %v", appendErr)
	}
	if len(c.St.S.AuthoritativeReadEpochs) == 0 {
		t.Fatal("expected AuthoritativeReadEpochs retained when pending event arrived before Phase 2")
	}
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta: %v", err)
	}
	if len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("AuthoritativeReadEpochs not cleared on subsequent ReplayLiveDelta: %+v", c.St.S.AuthoritativeReadEpochs)
	}
}

func TestClaimsTwoPhaseSaveFailureRollsBackAllFourMapsAndRoundSucceeds(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	var logs []string
	c.Logf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}

	// Publish ForgetEpoch==0 first, then seed unpublished ForgottenSources (persisted + in-memory)
	// so pre-digest drainLiveDeltaLocked retains it until Phase 1 publishes and Phase 2 attempts to
	// clear all four maps (ForgottenSources, AuthoritativeReadEpochs, forgottenEpoch, authReadEpoch).
	c.St.Lock()
	c.Publish()
	ep := c.recordForgetSourcesInMemory([]string{"oldherb"}, c.St.S.ForgetEpoch)
	c.St.S.ForgetEpoch = ep
	c.St.S.ForgottenSources = map[string]uint64{"oldherb": ep}
	c.St.Unlock()

	c.Phase2SaveHook = func() error {
		return errors.New("simulated phase 2 write error")
	}
	if _, err := c.RunDaily(context.Background(), "2026-11-03", false); err != nil {
		t.Fatalf("RunDaily must still succeed when Phase 2 save fails, got: %v", err)
	}

	// Verify ALL FOUR maps were restored (persisted + in-memory mirrors).
	if c.St.S.ForgottenSources["oldherb"] != ep {
		t.Fatalf("persisted ForgottenSources not rolled back: %+v", c.St.S.ForgottenSources)
	}
	if len(c.St.S.AuthoritativeReadEpochs) == 0 {
		t.Fatal("persisted AuthoritativeReadEpochs not rolled back")
	}
	c.forgetMu.Lock()
	memForgotten := c.forgottenEpoch["oldherb"]
	memAuthLen := len(c.authReadEpoch)
	c.forgetMu.Unlock()
	if memForgotten != ep || memAuthLen == 0 {
		t.Fatalf("in-memory mirrors not rolled back: forgotten=%d authLen=%d", memForgotten, memAuthLen)
	}
	rawDisk, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawDisk), `"authoritative_read_epochs"`) ||
		!strings.Contains(string(rawDisk), `"forgotten_sources"`) {
		t.Fatal("disk state.json must still carry Phase 1 epoch tables after Phase 2 failure")
	}
	logged := false
	for _, line := range logs {
		if strings.Contains(line, "claims epoch cleanup save failed") {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("expected Phase 2 failure log line, got %v", logs)
	}

	// Once Phase 2 save recovers, next quiescent commit clears all four maps and disk.
	c.Phase2SaveHook = nil
	if committed, err := c.TryDrainLiveDelta(); err != nil || !committed {
		t.Fatalf("TryDrainLiveDelta after recovery: committed=%v err=%v", committed, err)
	}
	if len(c.St.S.ForgottenSources) != 0 || len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("persisted tables not cleared after recovery: forgotten=%+v auth=%+v",
			c.St.S.ForgottenSources, c.St.S.AuthoritativeReadEpochs)
	}
	c.forgetMu.Lock()
	remMem := len(c.forgottenEpoch) + len(c.authReadEpoch)
	c.forgetMu.Unlock()
	if remMem != 0 {
		t.Fatalf("in-memory mirrors not cleared after recovery: rem=%d", remMem)
	}
}

func TestClaimsTwoPhaseCrashBetweenPhasesRecoversAndDoesNotBlockPostRestartFast(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	dir := c.St.Dir
	c.Live = &Live{}
	day := "2026-12-06"
	unitRef := "chats/kitchen-crash-p1p2"
	text := "store coffee beans away from oven heat"
	scDaily := []entry.Scope{{Kind: entry.ScopeProject, Name: "Roastery"}}
	scPostRestart := []entry.Scope{{Kind: entry.ScopeProject, Name: "Cafe"}}

	// Simulate crash strictly between Phase 1 (which persisted + published AuthoritativeReadEpochs)
	// and Phase 2 (prevented from saving by Phase2SaveHook).
	c.Phase2SaveHook = func() error { return errors.New("simulated crash before phase 2 write") }
	c.runMu.Lock()
	c.St.Lock()
	c.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-crash")
	c.forgetClaimsForUnitDayOnce(unitRef, day)
	id := c.Observe(synthGardenObsEntry(text, unitRef, day, scDaily, false, nil), "daily-crash")
	c.finishUnitClaimsReread(unitRef, day, false)
	c.finishClaimsReread()
	if err := c.DrainAndCommitLiveDeltaLocked(0); err != nil {
		c.St.Unlock()
		c.runMu.Unlock()
		t.Fatalf("DrainAndCommitLiveDeltaLocked: %v", err)
	}
	ep1 := c.St.S.ForgetEpoch
	c.St.Unlock()
	c.runMu.Unlock()

	// Process restarts from the Phase 1 state.json carrying AuthoritativeReadEpochs.
	st2, err := store.Open(dir)
	if err != nil {
		t.Fatalf("store.Open after crash: %v", err)
	}
	if st2.S.ForgetEpoch != ep1 || len(st2.S.AuthoritativeReadEpochs) == 0 {
		t.Fatalf("restarted state missing Phase 1 epoch table: epoch=%d map=%+v",
			st2.S.ForgetEpoch, st2.S.AuthoritativeReadEpochs)
	}
	c2 := &Curator{St: st2, Model: &stub.Model{}, Live: &Live{}, Now: c.Now}
	c2.St.Lock()
	c2.Publish()
	c2.St.Unlock()

	// Post-restart RunFast snapshots ForgetEpoch == ep1 (NOT older than Phase 1's authoritative read)
	// and appends an observation for the SAME (unit, day).
	snap := c2.snapshotForFast()
	if snap.ForgetEpoch != ep1 {
		t.Fatalf("restarted fast snapshot ForgetEpoch = %d, want %d", snap.ForgetEpoch, ep1)
	}
	fe := synthGardenObsEntry(text, unitRef, day, scPostRestart, false, nil)
	fe.Evidence[0].N = 15
	fe.ID = id
	obs, rej := buildClaimObservations(fe)
	if rej || len(obs) != 1 {
		t.Fatalf("buildClaimObservations: len=%d rej=%v", len(obs), rej)
	}
	if _, _, err := c2.St.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:            store.LiveDeltaFastObserve,
		At:              "2026-12-06T23:00:00Z",
		Day:             day,
		RunID:           "fast-after-restart",
		Entry:           fe,
		BaseForgetEpoch: snap.ForgetEpoch,
		ClaimObs:        obs,
	}); err != nil {
		t.Fatalf("LiveDelta Append: %v", err)
	}

	if _, err := c2.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta after restart: %v", err)
	}
	got := c2.St.S.Entries[id]
	if got == nil || got.Claims == nil || len(got.Claims.G) != 2 {
		t.Fatalf("post-restart fast observation was falsely blocked by leftover table: %+v", got)
	}
	if len(c2.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("AuthoritativeReadEpochs not cleared after restart commit: %+v", c2.St.S.AuthoritativeReadEpochs)
	}
	if c2.St.S.ForgetEpoch != ep1 {
		t.Fatalf("ForgetEpoch regressed after restart commit: got %d, want %d", c2.St.S.ForgetEpoch, ep1)
	}
}

func TestClaimsTwoPhaseForgetSourcesPersistsInPhase1AndClearsInPhase2WithoutSecondRetier(t *testing.T) {
	t.Setenv("ENKEEP_COLD_TIER", "on")
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	c.Now = func() time.Time { return time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC) }

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	c.St.Lock()
	c.St.S.ActiveDays = []string{"2026-09-01", "2026-12-06"}
	c.Observe(synthGardenObsEntry("prune rosemary stems in late spring", "chats/library-keep", "2026-12-06", sc, false, nil), "r1")
	c.Observe(synthGardenObsEntry("harvest orchard plums before frost", "chats/orchard-drop", "2026-12-06", sc, false, nil), "r2")
	coldLib := coldLiveDeltaEntry("check greenhouse vents every autumn", entry.Dormant, "2026-09-01", "chats/library-cold")
	coldDrop := coldLiveDeltaEntry("spray orchard bark in winter", entry.Dormant, "2026-09-01", "chats/orchard-cold")
	c.St.S.Entries[coldLib.ID] = coldLib
	c.St.S.Entries[coldDrop.ID] = coldDrop
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	if err := c.St.Retier("2026-12-06"); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	c.St.Unlock()

	var (
		retierHookRan      bool
		fastMuFreeInRetier bool
		betweenHookRan     bool
		coldLoadedBetween  bool
		phase1HadForgotten bool
		retiersBeforeP2    int64
		savesBeforeP2      int64
		manBeforeP2        *store.ColdManifest
		segsBeforeP2       []coldSegSnapshot
	)
	c.St.ColdRetierHook = func() {
		retierHookRan = true
		if c.fastMu.TryLock() {
			fastMuFreeInRetier = true
			c.fastMu.Unlock()
		}
	}
	c.BetweenCommitPhasesHook = func() {
		betweenHookRan = true
		coldLoadedBetween = c.St.ColdLoaded()
		retiersBeforeP2 = c.St.RetierCount()
		savesBeforeP2 = c.St.StateSaveCount()
		manBeforeP2 = c.St.ColdManifest()
		segsBeforeP2 = snapshotColdSegments(t, c.St.Dir, manBeforeP2)
		if raw, rerr := os.ReadFile(filepath.Join(c.St.Dir, "state.json")); rerr == nil {
			s := string(raw)
			phase1HadForgotten = strings.Contains(s, `"forgotten_sources"`) && strings.Contains(s, `"forget_epoch"`)
		}
	}

	removed, err := c.ForgetSources([]string{"orchard"})
	if err != nil {
		t.Fatalf("ForgetSources(orchard): %v", err)
	}
	if removed == 0 {
		t.Fatal("expected ForgetSources(orchard) to remove entries")
	}
	if !retierHookRan || !fastMuFreeInRetier {
		t.Fatalf("expected fastMu free during ForgetSources Phase 1 RetierHeld: ran=%v free=%v",
			retierHookRan, fastMuFreeInRetier)
	}
	if !betweenHookRan || coldLoadedBetween || !phase1HadForgotten {
		t.Fatalf("Phase 1 ForgetSources checks failed: ran=%v coldLoaded=%v hadForgotten=%v",
			betweenHookRan, coldLoadedBetween, phase1HadForgotten)
	}
	if c.St.RetierCount() != retiersBeforeP2 {
		t.Fatalf("ForgetSources Phase 2 triggered cold re-tier: before=%d after=%d", retiersBeforeP2, c.St.RetierCount())
	}
	if c.St.StateSaveCount() != savesBeforeP2+1 {
		t.Fatalf("ForgetSources Phase 2 save count = %d, want %d", c.St.StateSaveCount(), savesBeforeP2+1)
	}
	assertColdSegmentsUnchanged(t, c.St.Dir, manBeforeP2, segsBeforeP2, c.St.ColdManifest())

	rawAfter, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawAfter), `"forgotten_sources"`) {
		t.Fatal("state.json still contains forgotten_sources after Phase 2 clear")
	}
	if strings.Contains(string(rawAfter), "orchard") {
		t.Fatalf("forgotten source orchard remained in state.json")
	}
	if c.St.S.ForgetEpoch != 1 {
		t.Fatalf("ForgetEpoch = %d, want 1", c.St.S.ForgetEpoch)
	}

	// Zero-hit ForgetSources with drainSeq > 0 must ALSO persist ForgottenSources in Phase 1
	// and clear it in Phase 2 without a second cold re-tier.
	c.St.ColdRetierHook = nil
	phase1HadZeroHitForgotten := false
	c.BetweenCommitPhasesHook = func() {
		retiersBeforeP2 = c.St.RetierCount()
		if raw, rerr := os.ReadFile(filepath.Join(c.St.Dir, "state.json")); rerr == nil {
			phase1HadZeroHitForgotten = strings.Contains(string(raw), `"absent"`)
		}
	}
	if _, _, err := c.St.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:     store.LiveDeltaFastSeen,
		At:       "2026-12-06T12:05:00Z",
		Day:      "2026-12-06",
		RunID:    "fast-before-zerohit",
		FastSeen: map[string]int{"chats/library-keep@2026-12-06": 2},
	}); err != nil {
		t.Fatalf("LiveDelta Append: %v", err)
	}
	if rem2, err := c.ForgetSources([]string{"absent"}); err != nil || rem2 != 0 {
		t.Fatalf("zero-hit ForgetSources with drainSeq>0: removed=%d err=%v", rem2, err)
	}
	if !phase1HadZeroHitForgotten {
		t.Fatal("zero-hit ForgetSources with drainSeq>0 must persist ForgottenSources in Phase 1")
	}
	if c.St.RetierCount() != retiersBeforeP2 {
		t.Fatalf("zero-hit ForgetSources Phase 2 triggered cold re-tier: before=%d after=%d", retiersBeforeP2, c.St.RetierCount())
	}
	if len(c.St.S.ForgottenSources) != 0 || c.St.S.ForgetEpoch != 2 {
		t.Fatalf("zero-hit ForgetSources Phase 2 state: forgotten=%+v epoch=%d", c.St.S.ForgottenSources, c.St.S.ForgetEpoch)
	}
}

func TestClaimsTwoPhaseForgetSourcesPhase2SaveFailureRollsBackAllFourMaps(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Live = &Live{}
	var logs []string
	c.Logf = func(format string, args ...any) {
		logs = append(logs, fmt.Sprintf(format, args...))
	}

	// Seed surviving and target-source entries, then run a contended daily pass so
	// AuthoritativeReadEpochs is legitimately published and persisted before ForgetSources.
	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	c.St.Lock()
	keepID := c.Observe(synthGardenObsEntry("check seed tray drainage before watering", "chats/library-keep", "2026-11-03", sc, false, nil), "r1")
	dropID := c.Observe(synthGardenObsEntry("prune orchard branches before frost", "chats/orchard-drop", "2026-11-03", sc, false, nil), "r2")
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	c.St.Unlock()

	c.fastMu.Lock()
	_, err := c.RunDaily(context.Background(), "2026-11-03", false)
	c.fastMu.Unlock()
	if err != nil {
		t.Fatalf("contended RunDaily: %v", err)
	}
	epDaily := c.St.S.ForgetEpoch
	if epDaily == 0 || len(c.St.S.AuthoritativeReadEpochs) == 0 {
		t.Fatalf("expected published AuthoritativeReadEpochs after contended daily pass, got epoch=%d map=%+v",
			epDaily, c.St.S.AuthoritativeReadEpochs)
	}
	if snap := c.Live.Snapshot(); snap == nil || snap.State == nil || len(snap.State.AuthoritativeReadEpochs) == 0 {
		t.Fatal("expected AuthoritativeReadEpochs published on Live snapshot prior to ForgetSources")
	}

	// Inject Phase 2 save failure on ForgetSources(["orchard"]):
	// Phase 1 must commit the forget + ForgottenSources + ForgetEpoch, Phase 2 must roll back
	// all four maps (persisted and in-memory), and ForgetSources must still return success.
	c.Phase2SaveHook = func() error {
		return errors.New("simulated forget phase 2 write error")
	}
	removed, err := c.ForgetSources([]string{"orchard"})
	if err != nil {
		t.Fatalf("ForgetSources must still succeed when Phase 2 save fails, got: %v", err)
	}
	if removed == 0 {
		t.Fatal("expected ForgetSources(orchard) to remove orchard entry")
	}
	epForget := c.St.S.ForgetEpoch
	if epForget <= epDaily {
		t.Fatalf("ForgetEpoch did not advance in ForgetSources Phase 1: daily=%d forget=%d", epDaily, epForget)
	}
	if c.St.S.ForgottenSources["orchard"] != epForget {
		t.Fatalf("persisted ForgottenSources not rolled back: %+v", c.St.S.ForgottenSources)
	}
	if len(c.St.S.AuthoritativeReadEpochs) == 0 {
		t.Fatal("persisted AuthoritativeReadEpochs not rolled back")
	}
	c.forgetMu.Lock()
	memForgotten := c.forgottenEpoch["orchard"]
	memAuthLen := len(c.authReadEpoch)
	c.forgetMu.Unlock()
	if memForgotten != epForget || memAuthLen == 0 {
		t.Fatalf("in-memory mirrors not rolled back: forgotten=%d authLen=%d", memForgotten, memAuthLen)
	}

	// Verify disk state.json reflects Phase 1 commit: orchard entry removed, keep entry intact,
	// and both epoch tables + ForgetEpoch still persisted on disk.
	diskState, err := store.Load(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatalf("store.Load after Phase 2 failure: %v", err)
	}
	if diskState.Entries[dropID] != nil {
		t.Fatal("forgotten orchard entry still present on disk after Phase 1 commit")
	}
	if diskState.Entries[keepID] == nil {
		t.Fatal("surviving library entry missing on disk")
	}
	if diskState.ForgetEpoch != epForget || diskState.ForgottenSources["orchard"] != epForget || len(diskState.AuthoritativeReadEpochs) == 0 {
		t.Fatalf("disk state.json missing Phase 1 forget/epoch tables: epoch=%d forgotten=%+v auth=%+v",
			diskState.ForgetEpoch, diskState.ForgottenSources, diskState.AuthoritativeReadEpochs)
	}
	logged := false
	for _, line := range logs {
		if strings.Contains(line, "claims epoch cleanup save failed") {
			logged = true
		}
	}
	if !logged {
		t.Fatalf("expected Phase 2 failure log line, got %v", logs)
	}

	// Once Phase 2 save recovers, the next quiescent commit clears all four maps and disk tables.
	c.Phase2SaveHook = nil
	if committed, err := c.TryDrainLiveDelta(); err != nil || !committed {
		t.Fatalf("TryDrainLiveDelta after forget Phase 2 recovery: committed=%v err=%v", committed, err)
	}
	if len(c.St.S.ForgottenSources) != 0 || len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("persisted tables not cleared after recovery: forgotten=%+v auth=%+v",
			c.St.S.ForgottenSources, c.St.S.AuthoritativeReadEpochs)
	}
	c.forgetMu.Lock()
	remMem := len(c.forgottenEpoch) + len(c.authReadEpoch)
	c.forgetMu.Unlock()
	if remMem != 0 {
		t.Fatalf("in-memory mirrors not cleared after recovery: rem=%d", remMem)
	}
	if c.St.S.ForgetEpoch != epForget {
		t.Fatalf("ForgetEpoch regressed after recovery: got %d, want %d", c.St.S.ForgetEpoch, epForget)
	}
	rawCleared, err := os.ReadFile(filepath.Join(c.St.Dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCleared), `"forgotten_sources"`) ||
		strings.Contains(string(rawCleared), `"authoritative_read_epochs"`) ||
		strings.Contains(string(rawCleared), "orchard") {
		t.Fatalf("state.json after recovery still contains epoch tables or forgotten source")
	}
}

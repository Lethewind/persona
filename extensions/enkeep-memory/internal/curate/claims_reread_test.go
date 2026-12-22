package curate

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

// memClaimsBank is a synthetic hot+cold claimsBank for verifying all four
// rules of the day re-read contract before wiring Entry.Claims into Curator.
type memClaimsBank struct {
	hot     map[string]*entry.Claims
	cold    map[string]*entry.Claims
	faulted []string
	forgets []string
}

func newMemClaimsBank() *memClaimsBank {
	return &memClaimsBank{
		hot:  map[string]*entry.Claims{},
		cold: map[string]*entry.Claims{},
	}
}

func (b *memClaimsBank) ensureHot(id string) *entry.Claims {
	c := b.hot[id]
	if c == nil {
		if cc, ok := b.cold[id]; ok {
			c = cc
			b.hot[id] = c
			delete(b.cold, id)
			b.faulted = append(b.faulted, id)
		} else {
			c = entry.NewClaims()
			b.hot[id] = c
		}
	}
	return c
}

func (b *memClaimsBank) RangeClaims(fn func(id string, c *entry.Claims) error) error {
	for id, c := range b.hot {
		if err := fn(id, c); err != nil {
			return err
		}
	}
	for id, c := range b.cold {
		if _, inHot := b.hot[id]; inHot {
			continue
		}
		if err := fn(id, c); err != nil {
			return err
		}
	}
	return nil
}

func (b *memClaimsBank) LoadClaims(id string) (*entry.Claims, error) {
	if c, ok := b.hot[id]; ok {
		return c, nil
	}
	if c, ok := b.cold[id]; ok {
		b.hot[id] = c
		delete(b.cold, id)
		b.faulted = append(b.faulted, id)
		return c, nil
	}
	return nil, nil
}

func (b *memClaimsBank) AfterForget(id, unit, day string, c *entry.Claims) error {
	b.forgets = append(b.forgets, fmt.Sprintf("%s|%s|%s", id, unit, day))
	return nil
}

func (b *memClaimsBank) RestoreBackup(id string, slice *entry.Claims) error {
	if slice == nil {
		return nil
	}
	cur := b.ensureHot(id)
	merged, err := entry.MergeClaims(cur, slice)
	if err != nil {
		return err
	}
	b.hot[id] = merged
	return nil
}

func (b *memClaimsBank) observe(t *testing.T, id string, raw entry.ClaimKey, sit, exc, unit, day string, rows []entry.ClaimCoord) {
	t.Helper()
	obs, err := entry.NewClaimObs(raw, sit, exc, unit, day, false, rows)
	if err != nil {
		t.Fatalf("NewClaimObs(%s, %s, %s): %v", id, unit, day, err)
	}
	c := b.ensureHot(id)
	if _, err := c.Observe(obs); err != nil {
		t.Fatalf("Observe(%s): %v", id, err)
	}
}

func syntheticGardenCoord(space string) []entry.ClaimCoord {
	return []entry.ClaimCoord{{
		S:   entry.SrcChat,
		Sp:  space,
		Cls: string(entry.SessionDirectHuman),
	}}
}

// Rule 1: Authoritative re-read forgets stale groups/entries for (unit, day)
// before inserting new observations, including 0-observation re-reads.
func TestClaimsRereadRule1ForgetBeforeInsert(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	bank := newMemClaimsBank()

	keyOld := entry.ClaimKey{
		Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}},
		Ss: entry.ClaimStated,
		D:  true,
	}
	keyNew := entry.ClaimKey{
		Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Conservatory"}},
		Ss: entry.ClaimStated,
		D:  true,
	}
	keyDropped := entry.ClaimKey{
		Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "ToolShed"}},
		Ss: entry.ClaimStated,
		D:  true,
	}

	// Prior pass wrote two entries on (chats/garden-club, 2026-12-05), plus one
	// sighting on an earlier day (2026-12-04) that must survive re-reading Dec 05.
	bank.observe(t, "e-water", keyOld, "morning mist", "", "chats/garden-club", "2026-12-05", syntheticGardenCoord("greenhouse"))
	bank.observe(t, "e-water", keyOld, "morning mist", "", "chats/garden-club", "2026-12-04", syntheticGardenCoord("greenhouse"))
	bank.observe(t, "e-dropped", keyDropped, "lock shed", "", "chats/garden-club", "2026-12-05", syntheticGardenCoord("shed"))

	roundKey := claimsDailyRoundKey("2026-12-05", "daily/21", "r1", true)
	pass, err := newClaimsRereadPass(st.S, roundKey, "2026-12-05", bank)
	if err != nil {
		t.Fatal(err)
	}

	// Re-read (chats/garden-club, 2026-12-05): phrasing on e-water changed to
	// keyNew, and e-dropped was not extracted at all.
	didForget, affected, err := pass.ForgetUnitDayOnce("chats/garden-club", "2026-12-05")
	if err != nil {
		t.Fatal(err)
	}
	if !didForget {
		t.Fatal("expected first ForgetUnitDayOnce in round to run")
	}
	sort.Strings(affected)
	if !reflect.DeepEqual(affected, []string{"e-dropped", "e-water"}) {
		t.Fatalf("affected = %v, want [e-dropped e-water]", affected)
	}

	// Insert only the new reading for e-water.
	bank.observe(t, "e-water", keyNew, "morning mist", "", "chats/garden-club", "2026-12-05", syntheticGardenCoord("greenhouse"))
	pass.RecordObserved("e-water", "chats/garden-club", "2026-12-05")
	pass.Finish()

	// e-dropped lost its only sighting on Dec 05 and now has 0 groups.
	if len(bank.hot["e-dropped"].G) != 0 {
		t.Fatalf("e-dropped should have 0 groups after re-read, got %+v", bank.hot["e-dropped"].G)
	}
	// e-water keeps Dec 04 under keyOld and has ONLY Dec 05 under keyNew (never both on Dec 05).
	ew := bank.hot["e-water"]
	if len(ew.G) != 2 {
		t.Fatalf("e-water expected 2 groups (Dec 04 old + Dec 05 new), got %d", len(ew.G))
	}
	if !ew.HasUnitDay("chats/garden-club", "2026-12-04") || !ew.HasUnitDay("chats/garden-club", "2026-12-05") {
		t.Fatal("e-water missing expected days")
	}
	for _, g := range ew.G {
		if g.K.Sc[0].N == "greenhouse" {
			if g.LastDay() != "2026-12-04" || g.Sightings() != 1 {
				t.Fatalf("old group should hold only Dec 04, got last=%s sightings=%d", g.LastDay(), g.Sightings())
			}
		} else if g.K.Sc[0].N == "conservatory" {
			if g.FirstDay() != "2026-12-05" || g.LastDay() != "2026-12-05" || g.Sightings() != 1 {
				t.Fatalf("new group should hold only Dec 05, got first=%s last=%s sightings=%d", g.FirstDay(), g.LastDay(), g.Sightings())
			}
		} else {
			t.Fatalf("unexpected scope in group: %+v", g.K.Sc)
		}
	}

	// A 0-observation re-read of Dec 05 clears e-water's Dec 05 group completely.
	roundKey2 := claimsDailyRoundKey("2026-12-05", "daily/21", "r2", true)
	pass2, err := newClaimsRereadPass(st.S, roundKey2, "2026-12-05", bank)
	if err != nil {
		t.Fatal(err)
	}
	didForget2, affected2, err := pass2.ForgetUnitDayOnce("chats/garden-club", "2026-12-05")
	if err != nil {
		t.Fatal(err)
	}
	if !didForget2 || !reflect.DeepEqual(affected2, []string{"e-water"}) {
		t.Fatalf("zero-obs re-read = (%v, %v), want (true, [e-water])", didForget2, affected2)
	}
	pass2.Finish()
	if bank.hot["e-water"].HasUnitDay("chats/garden-club", "2026-12-05") {
		t.Fatal("zero-observation re-read must leave no Dec 05 sighting")
	}
	if !bank.hot["e-water"].HasUnitDay("chats/garden-club", "2026-12-04") {
		t.Fatal("zero-observation re-read of Dec 05 must not disturb Dec 04")
	}
}

// Rule 2: Multi-part unit forgets only once per round, survives crash/pause
// checkpoint resume via state.json, omits claims_reread after normal Finish,
// and allows a subsequent round to forget again.
func TestClaimsRereadRule2OncePerRoundAndCheckpointResume(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	bank := newMemClaimsBank()
	keyStale := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "OldCatalog"}}, Ss: entry.ClaimStated, D: true}
	keyPart1 := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "LibraryEast"}}, Ss: entry.ClaimStated, D: true}
	keyPart2 := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "LibraryWest"}}, Ss: entry.ClaimStated, D: true}

	// Seed a stale sighting from an earlier pass for (chats/library-desk, 2026-12-06).
	bank.observe(t, "e-stale", keyStale, "", "", "chats/library-desk", "2026-12-06", syntheticGardenCoord("library"))

	roundKey := claimsDailyRoundKey("2026-12-06", "daily/21", "r1", false)
	pass1, err := newClaimsRereadPass(st.S, roundKey, "2026-12-06", bank)
	if err != nil {
		t.Fatal(err)
	}

	// Part 1 of (chats/library-desk, 2026-12-06): forgets stale, inserts e-part1.
	didForget, affected, err := pass1.ForgetUnitDayOnce("chats/library-desk", "2026-12-06")
	if err != nil {
		t.Fatal(err)
	}
	if !didForget || !reflect.DeepEqual(affected, []string{"e-stale"}) {
		t.Fatalf("part 1 forget = (%v, %v), want (true, [e-stale])", didForget, affected)
	}
	bank.observe(t, "e-part1", keyPart1, "index shelves", "", "chats/library-desk", "2026-12-06", syntheticGardenCoord("library"))
	pass1.RecordObserved("e-part1", "chats/library-desk", "2026-12-06")

	// Also test brand-new unit with zero prior entries on part 1: marker must
	// still be set so part 2 does not wipe part 1's brand-new sighting.
	didForgetNew, affectedNew, err := pass1.ForgetUnitDayOnce("chats/kitchen-notes", "2026-12-06")
	if err != nil {
		t.Fatal(err)
	}
	if !didForgetNew || len(affectedNew) != 0 {
		t.Fatalf("brand-new unit part 1 = (%v, %v), want (true, [])", didForgetNew, affectedNew)
	}
	bank.observe(t, "e-kitchen-1", keyPart1, "stock flour", "", "chats/kitchen-notes", "2026-12-06", syntheticGardenCoord("kitchen"))
	pass1.RecordObserved("e-kitchen-1", "chats/kitchen-notes", "2026-12-06")

	// Simulate checkpoint save + process pause/crash BEFORE part 2 runs.
	pass1.Release()
	st.Lock()
	if err := st.Save(); err != nil {
		st.Unlock()
		t.Fatalf("checkpoint Save: %v", err)
	}
	st.Unlock()

	// Reopen state.json from disk as a fresh process.
	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatalf("reopen after crash: %v", err)
	}
	if len(reopened.S.ClaimsReread[roundKey]) != 2 {
		t.Fatalf("restored ClaimsReread[%s] = %v, want 2 tokens", roundKey, reopened.S.ClaimsReread[roundKey])
	}

	// Resume same round for Part 2 of both units.
	passResumed, err := newClaimsRereadPass(reopened.S, roundKey, "2026-12-06", bank)
	if err != nil {
		t.Fatal(err)
	}
	didForgetP2, affectedP2, err := passResumed.ForgetUnitDayOnce("chats/library-desk", "2026-12-06")
	if err != nil {
		t.Fatal(err)
	}
	if didForgetP2 || len(affectedP2) != 0 {
		t.Fatalf("resumed part 2 must NOT re-forget: got (%v, %v)", didForgetP2, affectedP2)
	}
	bank.observe(t, "e-part2", keyPart2, "check returns", "", "chats/library-desk", "2026-12-06", syntheticGardenCoord("library"))
	passResumed.RecordObserved("e-part2", "chats/library-desk", "2026-12-06")

	didForgetKitchenP2, affectedKitchenP2, err := passResumed.ForgetUnitDayOnce("chats/kitchen-notes", "2026-12-06")
	if err != nil {
		t.Fatal(err)
	}
	if didForgetKitchenP2 || len(affectedKitchenP2) != 0 {
		t.Fatalf("resumed brand-new unit part 2 must NOT re-forget: got (%v, %v)", didForgetKitchenP2, affectedKitchenP2)
	}

	// Both Part 1 and Part 2 sightings survive; stale sighting stays gone.
	if len(bank.hot["e-stale"].G) != 0 {
		t.Fatal("stale entry should remain forgotten")
	}
	if !bank.hot["e-part1"].HasUnitDay("chats/library-desk", "2026-12-06") {
		t.Fatal("part 1 entry was wrongly wiped on resumed part 2")
	}
	if !bank.hot["e-part2"].HasUnitDay("chats/library-desk", "2026-12-06") {
		t.Fatal("part 2 entry missing")
	}
	if !bank.hot["e-kitchen-1"].HasUnitDay("chats/kitchen-notes", "2026-12-06") {
		t.Fatal("brand-new unit part 1 entry was wrongly wiped on part 2")
	}

	// Normal round completion clears ClaimsReread and omits it from state.json.
	passResumed.Finish()
	if reopened.S.ClaimsReread != nil {
		t.Fatalf("ClaimsReread should be nil after Finish, got %v", reopened.S.ClaimsReread)
	}
	reopened.Lock()
	if err := reopened.Save(); err != nil {
		reopened.Unlock()
		t.Fatalf("final Save: %v", err)
	}
	reopened.Unlock()
	raw, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "claims_reread") {
		t.Fatal("quiescent state.json must omit claims_reread after round finishes")
	}

	// A subsequent forced rerun on the same day runs ForgetUnitDayOnce cleanly.
	forceKey := claimsDailyRoundKey("2026-12-06", "daily/21", "r1", true)
	passForce, err := newClaimsRereadPass(reopened.S, forceKey, "2026-12-06", bank)
	if err != nil {
		t.Fatal(err)
	}
	didForgetForce, affectedForce, err := passForce.ForgetUnitDayOnce("chats/library-desk", "2026-12-06")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(affectedForce)
	if !didForgetForce || !reflect.DeepEqual(affectedForce, []string{"e-part1", "e-part2"}) {
		t.Fatalf("subsequent forced rerun = (%v, %v), want (true, [e-part1 e-part2])", didForgetForce, affectedForce)
	}
	passForce.Finish()
}

// Rule 3: Nightly authoritative pass overriding daytime fast-path writes goes
// through the exact same ForgetUnitDayOnce path.
func TestClaimsRereadRule3NightlyOverridesFastPath(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	bank := newMemClaimsBank()
	keyFast := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Pantry"}}, Ss: entry.ClaimStated, D: true}
	keyNightly := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Bakehouse"}}, Ss: entry.ClaimStated, D: true}

	// Daytime fast-path writes incremental sighting directly (no day-forget).
	bank.observe(t, "e-fast-only", keyFast, "check oven", "", "chats/kitchen-notes", "2026-12-06", syntheticGardenCoord("kitchen"))
	bank.observe(t, "e-shared", keyFast, "check timer", "", "chats/kitchen-notes", "2026-12-06", syntheticGardenCoord("kitchen"))
	// Earlier day sighting on e-shared must remain untouched.
	bank.observe(t, "e-shared", keyNightly, "check timer", "", "chats/kitchen-notes", "2026-12-03", syntheticGardenCoord("kitchen"))

	// Nightly authoritative pass runs through ForgetUnitDayOnce.
	roundKey := claimsDailyRoundKey("2026-12-06", "daily/21", "r1", false)
	pass, err := newClaimsRereadPass(st.S, roundKey, "2026-12-06", bank)
	if err != nil {
		t.Fatal(err)
	}
	didForget, affected, err := pass.ForgetUnitDayOnce("chats/kitchen-notes", "2026-12-06")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(affected)
	if !didForget || !reflect.DeepEqual(affected, []string{"e-fast-only", "e-shared"}) {
		t.Fatalf("nightly override forget = (%v, %v), want (true, [e-fast-only e-shared])", didForget, affected)
	}
	// Nightly pass writes authoritative reading only for e-shared (dropping fast-only false positive).
	bank.observe(t, "e-shared", keyNightly, "check timer", "", "chats/kitchen-notes", "2026-12-06", syntheticGardenCoord("kitchen"))
	pass.RecordObserved("e-shared", "chats/kitchen-notes", "2026-12-06")
	pass.Finish()

	if len(bank.hot["e-fast-only"].G) != 0 {
		t.Fatalf("fast-path-only entry must be wiped by nightly pass, got %+v", bank.hot["e-fast-only"].G)
	}
	es := bank.hot["e-shared"]
	if len(es.G) != 1 || es.G[0].K.Sc[0].N != "bakehouse" || es.G[0].Sightings() != 2 {
		t.Fatalf("e-shared should hold only authoritative bakehouse group across Dec 03 + Dec 06, got %+v", es.G)
	}
}

// Rule 4: Reverse index locates ALL entries holding (unit, day) across both
// hot and cold tiers without faulting in unrelated cold entries, matches full
// scan 100%, and stays fast on 5,000 synthetic entries.
func TestClaimsRereadRule4FindAllEntriesHotColdAndScale(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	bank := newMemClaimsBank()
	coord := syntheticGardenCoord("library")
	key := entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "ArchiveRoom"}}, Ss: entry.ClaimStated, D: true}

	// Build 5,000 synthetic entries: 4,000 hot + 1,000 cold across 500 units.
	// Target unit "chats/library-0042" on "2026-12-06" sits in 3 hot entries
	// and 2 cold entries; another cold entry holds the same unit on "2026-12-01"
	// and must NOT be faulted in during a targetDay="2026-12-06" pass.
	for i := 0; i < 4000; i++ {
		id := fmt.Sprintf("e-hot-%04d", i)
		unit := fmt.Sprintf("chats/library-%04d", i%500)
		day := fmt.Sprintf("2026-11-%02d", (i%28)+1)
		bank.observe(t, id, key, "", "", unit, day, coord)
	}
	for i := 0; i < 1000; i++ {
		id := fmt.Sprintf("e-cold-%04d", i)
		unit := fmt.Sprintf("chats/library-%04d", i%500)
		day := fmt.Sprintf("2026-10-%02d", (i%28)+1)
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(key, "", "", unit, day, false, coord)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatal(err)
		}
		bank.cold[id] = c
	}

	targetUnit := "chats/library-0042"
	targetDay := "2026-12-06"
	wantHits := []string{"e-cold-0042", "e-cold-0542", "e-hot-0042", "e-hot-0542", "e-hot-1042"}
	for _, id := range []string{"e-hot-0042", "e-hot-0542", "e-hot-1042"} {
		bank.observe(t, id, key, "", "", targetUnit, targetDay, coord)
	}
	for _, id := range []string{"e-cold-0042", "e-cold-0542"} {
		obs, err := entry.NewClaimObs(key, "", "", targetUnit, targetDay, false, coord)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bank.cold[id].Observe(obs); err != nil {
			t.Fatal(err)
		}
	}
	// Extra cold entry on same unit but DIFFERENT day (must not be faulted in).
	obsOtherDay, err := entry.NewClaimObs(key, "", "", targetUnit, "2026-12-01", false, coord)
	if err != nil {
		t.Fatal(err)
	}
	cOther := entry.NewClaims()
	if _, err := cOther.Observe(obsOtherDay); err != nil {
		t.Fatal(err)
	}
	bank.cold["e-cold-other-day"] = cOther

	// Compare full scan vs index build + lookup timing.
	scanStart := time.Now()
	scanned, err := scanClaimsBankUnitDay(bank, targetUnit, targetDay)
	if err != nil {
		t.Fatal(err)
	}
	scanDur := time.Since(scanStart)
	if !reflect.DeepEqual(scanned, wantHits) {
		t.Fatalf("full scan = %v, want %v", scanned, wantHits)
	}

	roundKey := claimsDailyRoundKey(targetDay, "daily/21", "r1", false)
	idxStart := time.Now()
	pass, err := newClaimsRereadPass(st.S, roundKey, targetDay, bank)
	if err != nil {
		t.Fatal(err)
	}
	idxBuildDur := time.Since(idxStart)

	lookupStart := time.Now()
	candidates := pass.idx.Candidates(targetUnit)
	lookupDur := time.Since(lookupStart)
	if !reflect.DeepEqual(candidates, wantHits) {
		t.Fatalf("index candidates = %v, want %v", candidates, wantHits)
	}
	t.Logf("5000 entries: fullScan=%v, indexBuild=%v, indexLookup=%v", scanDur, idxBuildDur, lookupDur)

	// Run ForgetUnitDayOnce: must touch all 5 hits and fault in ONLY the 2 matching cold entries.
	didForget, affected, err := pass.ForgetUnitDayOnce(targetUnit, targetDay)
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(affected)
	if !didForget || !reflect.DeepEqual(affected, wantHits) {
		t.Fatalf("ForgetUnitDayOnce = (%v, %v), want (true, %v)", didForget, affected, wantHits)
	}
	sort.Strings(bank.faulted)
	wantFaulted := []string{"e-cold-0042", "e-cold-0542"}
	if !reflect.DeepEqual(bank.faulted, wantFaulted) {
		t.Fatalf("faulted cold entries = %v, want %v (must not fault in unrelated days)", bank.faulted, wantFaulted)
	}
	if _, stillCold := bank.cold["e-cold-other-day"]; !stillCold {
		t.Fatal("unrelated cold entry on same unit/different day should remain cold")
	}

	// Verify multi-day pass (targetDay=="", e.g. weekly Revalidate) finds all entries too.
	revalKey := claimsRevalidateRoundKey("r2")
	revalPass, err := newClaimsRereadPass(st.S, revalKey, "", bank)
	if err != nil {
		t.Fatal(err)
	}
	didForgetReval, affectedReval, err := revalPass.ForgetUnitDayOnce(targetUnit, "2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	if !didForgetReval || !reflect.DeepEqual(affectedReval, []string{"e-cold-other-day"}) {
		t.Fatalf("revalidate ForgetUnitDayOnce = (%v, %v), want (true, [e-cold-other-day])", didForgetReval, affectedReval)
	}
	revalPass.Finish()
	pass.Finish()
}

// Verify future-version Claims store is never rewritten by ForgetUnitDayOnce.
func TestClaimsRereadSkipsFutureVersion(t *testing.T) {
	st := &store.State{}
	bank := newMemClaimsBank()
	// Construct a v2 store containing the target unit/day.
	c := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "Greenhouse"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/garden-club", "2026-12-06", false, syntheticGardenCoord("greenhouse"),
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatal(err)
	}
	c.V = entry.ClaimsVersion + 1
	bank.hot["e-future"] = c

	pass, err := newClaimsRereadPass(st, claimsDailyRoundKey("2026-12-06", "daily/21", "r1", false), "2026-12-06", bank)
	if err != nil {
		t.Fatal(err)
	}
	didForget, affected, err := pass.ForgetUnitDayOnce("chats/garden-club", "2026-12-06")
	if err != nil {
		t.Fatalf("future version should be skipped, not fail pass: %v", err)
	}
	if !didForget || len(affected) != 0 {
		t.Fatalf("got (%v, %v), want (true, [])", didForget, affected)
	}
	if len(bank.hot["e-future"].G) != 1 {
		t.Fatal("future-version store must remain untouched")
	}
	pass.Finish()
}

type claimsTestFuncModel func(ctx context.Context, r model.Request) (model.Response, error)

func (f claimsTestFuncModel) Complete(ctx context.Context, r model.Request) (model.Response, error) {
	return f(ctx, r)
}

func TestClaimsRevalidateBeginClearsStaleRoundMarker(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.St.Lock()
	defer c.St.Unlock()

	sc := []entry.Scope{{Kind: entry.ScopeProject, Name: "Greenhouse"}}
	id := c.Observe(synthGardenObsEntry("check garden hose brass fittings", "chats/garden-stale", "2026-12-01", sc, false, nil), "r1")
	if id == "" {
		t.Fatal("Observe failed")
	}
	// Simulate a leftover marker from an earlier failed revalidation run.
	c.St.S.ClaimsReread = map[string][]string{
		claimsRevalidateRoundKey("rules/5"): {"chats/garden-stale@2026-12-01"},
	}

	c.beginRevalidateClaimsReread("rules/5", "reval-2")
	defer c.releaseClaimsReread()
	if c.St.S.ClaimsReread != nil {
		t.Fatalf("beginRevalidateClaimsReread did not clear stale marker: %v", c.St.S.ClaimsReread)
	}
	didForget, affected, err := c.claimsReread.ForgetUnitDayOnce("chats/garden-stale", "2026-12-01")
	if err != nil {
		t.Fatalf("ForgetUnitDayOnce: %v", err)
	}
	if !didForget || len(affected) != 1 || affected[0] != id {
		t.Fatalf("expected fresh revalidation to forget stale unit, got didForget=%v affected=%v", didForget, affected)
	}
	c.finishClaimsReread()
}

func TestClaimsRereadTriageDropForgetsAndModelRefusalPreserves(t *testing.T) {
	c, _ := newCurator(t, &stub.Model{}, "shadow")
	c.Cfg.Language = "en"
	c.Now = func() time.Time { return time.Date(2026, 12, 6, 22, 0, 0, 0, time.UTC) }
	c.St.Lock()
	defer c.St.Unlock()

	// Part A: triage-dropped unit forgets existing Claims without freezing unfrozen legacy entries.
	scPantry := []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}
	dropID := c.Observe(synthGardenObsEntry("label glass preserve jars by harvest week", "chats/noise-drop", "2026-12-06", scPantry, false, nil), "fast-1")
	legacyDrop := &entry.Entry{
		ID:      "e-legacy-drop-unfrozen",
		Facet:   entry.Interaction,
		Grain:   entry.Action,
		Text:    "legacy entry from noise-drop",
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Count:   1,
		Updated: "2026-12-06T08:00:00Z",
		Evidence: []entry.Evidence{{
			Source: entry.SrcChat,
			Ref:    "chats/noise-drop",
			Day:    "2026-12-06",
			N:      1,
			Who:    entry.WhoSelf,
			Role:   "user",
		}},
	}
	c.St.S.Entries[legacyDrop.ID] = legacyDrop

	// Part B setup: entry with prior group k1 (project:Pantry) on chats/persona-garden-refuse@2026-12-06.
	refuseText := "Before watering greenhouse seedlings, check soil moisture first."
	refuseID := c.Observe(synthGardenObsEntry(refuseText, "chats/persona-garden-refuse", "2026-12-06", scPantry, false, nil), "prev-run")
	if refuseID == "" {
		t.Fatal("initial Observe for refuse entry failed")
	}

	// Open authoritative round, forget triage-dropped unit, and run full-unit model refusal on persona-garden-refuse.
	c.beginDailyClaimsReread("2026-12-06", "daily/21", "rules/5", "daily-refuse")
	c.forgetDroppedUnitsClaimsReread("2026-12-06", []triage.Decision{
		{Chat: "chats/noise-drop", Action: triage.Drop},
		{Chat: "chats/persona-garden-refuse", Action: triage.Include},
	})

	// Triage-dropped unit was forgotten on entry with Claims (ReadableFor stays true), while legacy entry stayed nil.
	if c.St.S.Entries[dropID].Claims.HasUnitDay("chats/noise-drop", "2026-12-06") {
		t.Fatal("triage-dropped unit was not forgotten from Claims")
	}
	if ok, why := c.St.S.Entries[dropID].Claims.ReadableFor(c.St.S.Entries[dropID].Evidence); !ok {
		t.Fatalf("Claims not readable after triage-drop forget: %s", why)
	}
	if c.St.S.Entries[legacyDrop.ID].Claims != nil {
		t.Fatal("triage-drop must not freeze unfrozen legacy entries")
	}

	// Model refuses every batch of chats/persona-garden-refuse.
	u := &Unit{
		Ref:    "chats/persona-garden-refuse",
		Entity: "chats",
		Day:    "2026-12-06",
		Meta:   kbsrc.Meta{ID: "persona-garden-refuse", Name: "Greenhouse Assistant", Kind: "assistant", Source: "persona"},
		Lines: []norm.Line{
			{N: 1, Speaker: norm.Me, Body: "Always check soil moisture first before watering greenhouse seedlings."},
			{N: 2, Speaker: "Assistant", Body: "Noted, I will check soil moisture first."},
		},
		Who: map[int]string{1: entry.WhoSelf, 2: "person:assistant"},
	}
	dec := triage.Decision{
		Chat:   u.Ref,
		Action: triage.Include,
		Tier:   triage.TierOwn,
		Shown:  map[int]bool{1: true, 2: true},
	}
	owner := []string{"Gardener"}
	b := c.builder(u.Day, owner)
	runRefuse := &store.Run{ID: "daily-refuse", Counts: map[string]int{}}
	refusing := claimsTestFuncModel(func(ctx context.Context, r model.Request) (model.Response, error) {
		return model.Response{}, errDeclined
	})
	if err := c.batch("daily", u, dec, "", 0, runRefuse, func(d triage.Decision, part string) error {
		return c.digest(context.Background(), refusing, b, u, d, part, owner, nil, runRefuse)
	}); err != nil {
		t.Fatalf("refused batch returned unexpected error: %v", err)
	}
	if runRefuse.Counts["daily_refused_skipped"] == 0 {
		t.Fatalf("expected refused batch skip count > 0, got %+v", runRefuse.Counts)
	}
	// Prior k1 group MUST remain intact and (chats/persona-garden-refuse, 2026-12-06) MUST NOT be marked forgotten!
	afterRefuse := c.St.S.Entries[refuseID]
	if !afterRefuse.Claims.HasUnitDay("chats/persona-garden-refuse", "2026-12-06") {
		t.Fatal("full-unit model refusal wrongly wiped prior Claims group")
	}
	if claimsRereadHas(c.St.S, c.claimsReread.roundKey, "chats/persona-garden-refuse", "2026-12-06") {
		t.Fatal("full-unit model refusal must not mark (unit, day) as forgotten in ClaimsReread")
	}
	c.finishClaimsReread()

	// Subsequent rerun succeeds: forget-then-insert runs once, replacing k1 (Pantry) with k2 (Bakehouse).
	c.beginDailyClaimsReread("2026-12-06", "daily/21", "rules/5", "daily-rerun-ok")
	runOK := &store.Run{ID: "daily-rerun-ok", Counts: map[string]int{}}
	answerJSON := `{
  "observations": [
    {
      "facet": "interaction",
      "text": "Before watering greenhouse seedlings, check soil moisture first.",
      "situation": "Watering greenhouse seedlings",
      "choice": "Check soil moisture first",
      "domain": "life",
      "confidence": "high",
      "scope": "Bakehouse",
      "evidence": [
        {"n": 1, "quote": "check soil moisture first before watering greenhouse seedlings"}
      ],
      "impact": {
        "moment": "every_turn",
        "action": "Verify soil moisture level before watering any seedling trays"
      }
    }
  ]
}`
	succeeding := claimsTestFuncModel(func(ctx context.Context, r model.Request) (model.Response, error) {
		return model.Response{Text: answerJSON}, nil
	})
	if err := c.batch("daily", u, dec, "", 0, runOK, func(d triage.Decision, part string) error {
		return c.digest(context.Background(), succeeding, b, u, d, part, owner, nil, runOK)
	}); err != nil {
		t.Fatalf("succeeding rerun digest failed: %v", err)
	}
	// Calling ForgetUnitDayOnce a second time in the same round must be a no-op (forget happened once).
	didForgetAgain, _, err := c.claimsReread.ForgetUnitDayOnce("chats/persona-garden-refuse", "2026-12-06")
	if err != nil {
		t.Fatalf("second ForgetUnitDayOnce: %v", err)
	}
	if didForgetAgain {
		t.Fatal("second ForgetUnitDayOnce in the same round should be a no-op")
	}
	c.finishClaimsReread()

	final := c.St.S.Entries[refuseID]
	if ok, why := final.Claims.ReadableFor(final.Evidence); !ok {
		t.Fatalf("Claims not readable after succeeding rerun: %s", why)
	}
	if len(final.Claims.G) != 1 || len(final.Claims.G[0].K.Sc) != 1 || final.Claims.G[0].K.Sc[0].N != "bakehouse" {
		t.Fatalf("expected only Bakehouse group after rerun replaced Pantry, got %+v (rejections=%+v)", final.Claims.G, c.St.S.Rejections)
	}
}

func TestClaimsDailyRereadOpenRoundCostSynthetic(t *testing.T) {
	// Measure daily reread round-open latency and reverse-index heap overhead on
	// a synthetic 5,000-entry store (hot + cold tiered segments, spread over 30 days).
	const totalEntries = 5000
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	st.Lock()
	projects := []string{"Greenhouse", "ReadingRoom", "Pantry", "HerbBed", "ArchiveShelf"}
	spaces := []string{"greenhouse", "library", "kitchen"}
	targetDay := "2026-11-15"
	expectedTargetEntries := 0
	for i := 0; i < totalEntries; i++ {
		day := fmt.Sprintf("2026-11-%02d", (i%30)+1)
		ref := fmt.Sprintf("chats/%s-%03d", spaces[i%len(spaces)], i%120)
		proj := projects[i%len(projects)]
		cl := entry.NewClaims()
		obs, oerr := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}, Ss: entry.ClaimStated, D: true},
			"", "", ref, day, false, syntheticGardenCoord(spaces[i%len(spaces)]),
		)
		if oerr != nil {
			st.Unlock()
			t.Fatal(oerr)
		}
		if _, oerr = cl.Observe(obs); oerr != nil {
			st.Unlock()
			t.Fatal(oerr)
		}
		ev := []entry.Evidence{{Source: entry.SrcChat, Ref: ref, Day: day, N: 1, Who: entry.WhoSelf, Role: "user"}}
		cl.SetSeen(ev)
		status := entry.Stable
		if i%4 != 0 {
			status = entry.Dormant
		}
		e := &entry.Entry{
			ID:       fmt.Sprintf("e-open-%04d", i),
			Facet:    entry.Interaction,
			Grain:    entry.Action,
			Text:     fmt.Sprintf("synthetic checklist item %04d", i),
			Status:   status,
			Origin:   entry.Behavior,
			First:    day,
			Last:     day,
			Count:    1,
			Updated:  day + "T08:00:00Z",
			Evidence: ev,
			Claims:   cl,
		}
		store.InternEntry(e)
		st.S.Entries[e.ID] = e
		if day == targetDay {
			expectedTargetEntries++
		}
	}
	if err := st.Retier(""); err != nil {
		st.Unlock()
		t.Fatalf("Retier synthetic 5,000-entry store: %v", err)
	}
	st.Unlock()

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Lock()
	defer reopened.Unlock()
	c := &Curator{St: reopened}

	runtime.GC()
	runtime.GC()
	var msBefore, msAfter runtime.MemStats
	runtime.ReadMemStats(&msBefore)

	t0 := time.Now()
	pass, err := newClaimsRereadPass(reopened.S, claimsDailyRoundKey(targetDay, "daily/21", "rules/5", false), targetDay, &curatorClaimsBank{c: c, runID: "synth-open"})
	elapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("newClaimsRereadPass: %v", err)
	}

	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&msAfter)

	var heapDelta int64
	if msAfter.HeapAlloc > msBefore.HeapAlloc {
		heapDelta = int64(msAfter.HeapAlloc - msBefore.HeapAlloc)
	}
	indexedPairs := 0
	for _, set := range pass.idx.byUnit {
		indexedPairs += len(set)
	}
	t.Logf("daily reread open (total=%d hot=%d hasCold=%v targetDay=%s indexedUnits=%d indexedPairs=%d): elapsed=%s indexHeapDelta=%.1f KiB",
		totalEntries, len(reopened.S.Entries), reopened.HasColdTier(), targetDay,
		len(pass.idx.byUnit), indexedPairs, elapsed, float64(heapDelta)/1024)
	if indexedPairs != expectedTargetEntries {
		t.Fatalf("indexedPairs=%d want %d", indexedPairs, expectedTargetEntries)
	}
	if heapDelta > 4<<20 {
		t.Fatalf("daily reread index heap delta exceeded 4 MiB: %.2f MiB", float64(heapDelta)/(1<<20))
	}
	if elapsed > 5*time.Second {
		t.Fatalf("daily reread open round exceeded 5s on synthetic 5,000-entry store: %s", elapsed)
	}
	runtime.KeepAlive(pass)
	pass.Finish()
}

func TestClaimsPartialRefusalRestoresPreRoundGroupsAndCheckpointResume(t *testing.T) {
	// Subtest 1: Single-run split where Part 1 succeeds and Part 2 is refused.
	// Pre-round groups must be restored with zero net loss and no "already forgotten"
	// marker left behind, so a subsequent full rerun yields exact single-read results.
	t.Run("single_run_partial_refusal_then_full_rerun", func(t *testing.T) {
		c, _ := newCurator(t, &stub.Model{}, "shadow")
		c.Cfg.Language = "en"
		c.Now = func() time.Time { return time.Date(2026, 12, 6, 22, 0, 0, 0, time.UTC) }
		c.St.Lock()
		defer c.St.Unlock()

		unitRef := "chats/persona-garden-split"
		day := "2026-12-06"
		scPantry := []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}
		text1 := "Check soil moisture before watering seedling trays."
		text2 := "Wipe greenhouse glass panels before dawn."
		id1 := c.Observe(synthGardenObsEntry(text1, unitRef, day, scPantry, false, nil), "prev-run")
		id2 := c.Observe(synthGardenObsEntry(text2, unitRef, day, scPantry, false, nil), "prev-run")
		if id1 == "" || id2 == "" {
			t.Fatal("initial Observe failed")
		}

		u := &Unit{
			Ref:    unitRef,
			Entity: "chats",
			Day:    day,
			Meta:   kbsrc.Meta{ID: "persona-garden-split", Name: "Greenhouse Split", Kind: "assistant", Source: "persona"},
			Lines: []norm.Line{
				{N: 1, Speaker: norm.Me, Body: "Always check soil moisture before watering seedling trays."},
				{N: 2, Speaker: "Assistant", Body: "Noted on soil moisture checks."},
				{N: 3, Speaker: norm.Me, Body: "Keep the potting bench tidy after repotting."},
				{N: 4, Speaker: "Assistant", Body: "Understood."},
				{N: 5, Speaker: norm.Me, Body: "Label clay pots with chalk markers."},
				{N: 6, Speaker: norm.Me, Body: "Wipe greenhouse glass panels before dawn."},
				{N: 7, Speaker: "Assistant", Body: "Wipe greenhouse glass panels noted."},
				{N: 8, Speaker: norm.Me, Body: "Wipe greenhouse glass panels when frost clears."},
				{N: 9, Speaker: "Assistant", Body: "Wipe greenhouse glass panels reminder saved."},
				{N: 10, Speaker: norm.Me, Body: "Wipe greenhouse glass panels every Tuesday."},
			},
			Who: map[int]string{
				1: entry.WhoSelf, 2: "person:assistant", 3: entry.WhoSelf, 4: "person:assistant", 5: entry.WhoSelf,
				6: entry.WhoSelf, 7: "person:assistant", 8: entry.WhoSelf, 9: "person:assistant", 10: entry.WhoSelf,
			},
		}
		dec := triage.Decision{
			Chat:   unitRef,
			Action: triage.Include,
			Tier:   triage.TierOwn,
			Shown:  map[int]bool{1: true, 2: true, 3: true, 4: true, 5: true, 6: true, 7: true, 8: true, 9: true, 10: true},
		}
		owner := []string{"Gardener"}
		b := c.builder(day, owner)

		part1Answer := `{
  "observations": [
    {
      "facet": "interaction",
      "text": "Check soil moisture before watering seedling trays.",
      "situation": "Watering seedling trays",
      "choice": "Check soil moisture first",
      "domain": "life",
      "confidence": "high",
      "scope": "Bakehouse",
      "evidence": [
        {"n": 1, "quote": "check soil moisture before watering seedling trays"}
      ],
      "impact": {
        "moment": "every_turn",
        "action": "Remind the user to inspect compost dampness first when preparing irrigation"
      }
    }
  ]
}`
		partialModel := claimsTestFuncModel(func(ctx context.Context, r model.Request) (model.Response, error) {
			if strings.Contains(r.User, "Wipe greenhouse glass panels") {
				return model.Response{}, &model.UnreadableOutputError{Message: "cut off at max_tokens"}
			}
			return model.Response{Text: part1Answer}, nil
		})

		c.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-partial-1")
		runPartial := &store.Run{ID: "daily-partial-1", Counts: map[string]int{}}
		skippedBefore := countDailySkipped(runPartial.Refusals)
		if err := c.batch("daily", u, dec, "", 0, runPartial, func(d triage.Decision, part string) error {
			return c.digest(context.Background(), partialModel, b, u, d, part, owner, nil, runPartial)
		}); err != nil {
			t.Fatalf("partial unreadable batch returned error: %v", err)
		}
		hadRefusal := countDailySkipped(runPartial.Refusals) > skippedBefore
		if !hadRefusal {
			t.Fatalf("expected partial skipped count > 0, got %+v", runPartial.Refusals)
		}
		c.finishUnitClaimsReread(unitRef, day, hadRefusal)

		// Pre-round Pantry group on id2 (Part 2's entry) MUST be restored with zero net loss!
		got2 := c.St.S.Entries[id2]
		if !got2.Claims.HasUnitDay(unitRef, day) {
			t.Fatalf("partial refusal lost pre-round group on Part 2 entry: %+v", got2.Claims)
		}
		if ok, why := got2.Claims.ReadableFor(got2.Evidence); !ok {
			t.Fatalf("Part 2 entry Claims not readable after restore: %s", why)
		}
		if len(got2.Claims.G) != 1 || len(got2.Claims.G[0].K.Sc) != 1 || got2.Claims.G[0].K.Sc[0].N != "pantry" {
			t.Fatalf("Part 2 entry expected restored Pantry group, got %+v", got2.Claims.G)
		}
		// Pre-round Pantry group on id1 MUST also still be present alongside Part 1's Bakehouse group.
		got1 := c.St.S.Entries[id1]
		if ok, why := got1.Claims.ReadableFor(got1.Evidence); !ok {
			t.Fatalf("Part 1 entry Claims not readable after restore: %s", why)
		}
		sawPantry1, sawBakehouse1 := false, false
		for _, g := range got1.Claims.G {
			if len(g.K.Sc) == 1 && g.K.Sc[0].N == "pantry" {
				sawPantry1 = true
			}
			if len(g.K.Sc) == 1 && g.K.Sc[0].N == "bakehouse" {
				sawBakehouse1 = true
			}
		}
		if !sawPantry1 || !sawBakehouse1 {
			t.Fatalf("Part 1 entry should retain restored Pantry alongside Bakehouse, got %+v", got1.Claims.G)
		}
		// Must leave NO "already forgotten" marker and NO stale backup or authoritative-read epoch.
		if claimsRereadHas(c.St.S, c.claimsReread.roundKey, unitRef, day) {
			t.Fatal("partial refusal must unmark (unit, day) from ClaimsReread")
		}
		if len(c.St.S.ClaimsRereadBackups) != 0 {
			t.Fatalf("partial refusal restore must clear ClaimsRereadBackups, got %+v", c.St.S.ClaimsRereadBackups)
		}
		if c.St.S.AuthoritativeReadEpochs[claimRereadToken(unitRef, day)] != 0 {
			t.Fatalf("partial refusal restore must clear AuthoritativeReadEpochs for unit/day, got %+v", c.St.S.AuthoritativeReadEpochs)
		}
		c.finishClaimsReread()

		// Subsequent full rerun where both parts succeed must forget once and equal reading only the rerun.
		fullAnswer := `{
  "observations": [
    {
      "facet": "interaction",
      "text": "Check soil moisture before watering seedling trays.",
      "situation": "Watering seedling trays",
      "choice": "Check soil moisture first",
      "domain": "life",
      "confidence": "high",
      "scope": "HerbBed",
      "evidence": [
        {"n": 1, "quote": "check soil moisture before watering seedling trays"}
      ],
      "impact": {
        "moment": "every_turn",
        "action": "Remind the user to inspect compost dampness first when preparing irrigation"
      }
    },
    {
      "facet": "interaction",
      "text": "Wipe greenhouse glass panels before dawn.",
      "situation": "Morning greenhouse prep",
      "choice": "Wipe glass panels before dawn",
      "domain": "life",
      "confidence": "high",
      "scope": "HerbBed",
      "evidence": [
        {"n": 6, "quote": "Wipe greenhouse glass panels before dawn"}
      ],
      "impact": {
        "moment": "every_turn",
        "action": "Schedule a morning condensation cleaning step for the conservatory roof panes"
      }
    }
  ]
}`
		fullModel := claimsTestFuncModel(func(ctx context.Context, r model.Request) (model.Response, error) {
			return model.Response{Text: fullAnswer}, nil
		})
		c.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-full-2")
		runFull := &store.Run{ID: "daily-full-2", Counts: map[string]int{}}
		if err := c.batch("daily", u, dec, "", 0, runFull, func(d triage.Decision, part string) error {
			return c.digest(context.Background(), fullModel, b, u, d, part, owner, nil, runFull)
		}); err != nil {
			t.Fatalf("full rerun digest failed: %v", err)
		}
		c.finishUnitClaimsReread(unitRef, day, false)
		c.finishClaimsReread()

		for _, tc := range []struct {
			label string
			id    string
		}{{"part1", id1}, {"part2", id2}} {
			e := c.St.S.Entries[tc.id]
			if ok, why := e.Claims.ReadableFor(e.Evidence); !ok {
				t.Fatalf("%s entry Claims not readable after full rerun: %s", tc.label, why)
			}
			if len(e.Claims.G) != 1 || len(e.Claims.G[0].K.Sc) != 1 || e.Claims.G[0].K.Sc[0].N != "herbbed" {
				t.Fatalf("%s entry expected only HerbBed after full rerun, got %+v", tc.label, e.Claims.G)
			}
		}
	})

	// Subtest 2: Checkpoint resume across process restart.
	// Part 1 succeeds and checkpoints; process restarts; Part 2 is refused ->
	// persisted ClaimsRereadBackups restores pre-round groups with zero net loss.
	t.Run("checkpoint_resume_preserves_backup_across_restart", func(t *testing.T) {
		c1, _ := newCurator(t, &stub.Model{}, "shadow")
		dir := c1.St.Dir
		c1.Cfg.Language = "en"
		c1.Now = func() time.Time { return time.Date(2026, 12, 6, 22, 0, 0, 0, time.UTC) }

		unitRef := "chats/persona-garden-ckpt"
		day := "2026-12-06"
		scPantry := []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}
		text1 := "Stack terracotta pots upside down."
		text2 := "Store seed packets in airtight tins."

		c1.St.Lock()
		id1 := c1.Observe(synthGardenObsEntry(text1, unitRef, day, scPantry, false, nil), "prev-ckpt")
		id2 := c1.Observe(synthGardenObsEntry(text2, unitRef, day, scPantry, false, nil), "prev-ckpt")

		// Begin round, forget unit during Part 1, observe Part 1, then pause (modelDown) before Part 2.
		c1.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-ckpt-1")
		c1.forgetClaimsForUnitDayOnce(unitRef, day)
		c1.Observe(synthGardenObsEntry(text1, unitRef, day, []entry.Scope{{Kind: entry.ScopeProject, Name: "Bakehouse"}}, false, nil), "daily-ckpt-1")
		if c1.St.S.Entries[id2].Claims.HasUnitDay(unitRef, day) {
			c1.St.Unlock()
			t.Fatal("expected id2 forgotten after Part 1")
		}
		if len(c1.St.S.ClaimsRereadBackups) == 0 {
			c1.St.Unlock()
			t.Fatal("expected ClaimsRereadBackups populated while unit is in flight")
		}
		c1.releaseClaimsReread()
		if err := c1.St.Save(); err != nil {
			c1.St.Unlock()
			t.Fatalf("checkpoint Save: %v", err)
		}
		c1.St.Unlock()

		rawState, err := os.ReadFile(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(rawState), `"claims_reread_backups"`) {
			t.Fatalf("checkpoint state.json missing claims_reread_backups: %s", rawState)
		}

		// Simulate process restart: reopen store from disk and resume same roundKey.
		st2, err := store.Open(dir)
		if err != nil {
			t.Fatalf("store.Open after restart: %v", err)
		}
		c2 := &Curator{St: st2, Model: &stub.Model{}, Now: c1.Now}
		c2.St.Lock()
		defer c2.St.Unlock()

		c2.beginDailyClaimsReread(day, "daily/21", "rules/5", "daily-ckpt-2")
		if !claimsRereadHas(c2.St.S, c2.claimsReread.roundKey, unitRef, day) {
			t.Fatal("ClaimsReread marker did not survive checkpoint restart")
		}
		// Part 2 is refused after restart -> finishUnitClaimsReread(hadRefusal=true) restores from disk backup!
		c2.finishUnitClaimsReread(unitRef, day, true)
		c2.finishClaimsReread()

		got2 := c2.St.S.Entries[id2]
		if !got2.Claims.HasUnitDay(unitRef, day) {
			t.Fatalf("checkpoint-resumed partial refusal failed to restore id2 pre-round group: %+v", got2.Claims)
		}
		if ok, why := got2.Claims.ReadableFor(got2.Evidence); !ok {
			t.Fatalf("restored id2 Claims not readable: %s", why)
		}
		got1 := c2.St.S.Entries[id1]
		if ok, why := got1.Claims.ReadableFor(got1.Evidence); !ok {
			t.Fatalf("restored id1 Claims not readable: %s", why)
		}
		if len(c2.St.S.ClaimsReread) != 0 || len(c2.St.S.ClaimsRereadBackups) != 0 {
			t.Fatalf("expected ClaimsReread and ClaimsRereadBackups empty after finish, got %+v / %+v",
				c2.St.S.ClaimsReread, c2.St.S.ClaimsRereadBackups)
		}
	})
}

type singleSplitChatSource struct {
	kbsrc.Source
	chatID string
	day    string
	msgs   []wire.KBDayMessage
}

func (s *singleSplitChatSource) List(_ context.Context, kind string) ([]wire.KBEntry, error) {
	if kind == "chats" {
		t, _ := time.Parse("2006-01-02", s.day)
		return []wire.KBEntry{{Kind: "chats", ID: s.chatID, Name: "Greenhouse Assistant", Source: "persona", Updated: t.Add(23 * time.Hour)}}, nil
	}
	return nil, nil
}

func (s *singleSplitChatSource) Recent(_ context.Context, _, _ time.Time) ([]wire.KBEntry, error) {
	t, _ := time.Parse("2006-01-02", s.day)
	return []wire.KBEntry{{Kind: "chats", ID: s.chatID, Name: "Greenhouse Assistant", Source: "persona", Updated: t.Add(23 * time.Hour)}}, nil
}

func (s *singleSplitChatSource) Get(_ context.Context, kind, id string) (wire.KBDetail, error) {
	if kind == "chats" && id == s.chatID {
		meta, _ := json.Marshal(map[string]any{
			"id":     s.chatID,
			"name":   "Greenhouse Assistant",
			"kind":   "assistant",
			"source": "persona",
		})
		return wire.KBDetail{Kind: kind, ID: id, Meta: meta}, nil
	}
	return wire.KBDetail{}, kbsrc.ErrNotFound
}

func (s *singleSplitChatSource) Day(_ context.Context, chat, day string) (wire.KBDayResult, error) {
	if chat == s.chatID && day == s.day {
		return wire.KBDayResult{Day: day, Messages: s.msgs}, nil
	}
	return wire.KBDayResult{}, kbsrc.ErrNotFound
}

func TestClaimsDailyModelDownMidUnitRollsBackAndResumeSupersedesFastEvent(t *testing.T) {
	day := "2026-12-06"
	chatID := "persona-split-down"
	unitRef := "chats/" + chatID

	// Build 30 lines (~15,000 tokens > dailyBatchTokens=12000) so dailyParts splits
	// into two parts: Part A (containing line 1) and Part B (containing line 30).
	filler := strings.Repeat("greenhouse potting bench inventory notes ", 44) // ~1800 chars, ~515 tokens
	msgs := make([]wire.KBDayMessage, 30)
	msgs[0] = wire.KBDayMessage{N: 1, Text: "09:00 " + norm.Me + ": Always check soil moisture before watering seedling trays. " + filler}
	for i := 1; i < 29; i++ {
		msgs[i] = wire.KBDayMessage{N: i + 1, Text: fmt.Sprintf("09:%02d %s: %s", i, norm.Me, filler)}
	}
	msgs[29] = wire.KBDayMessage{N: 30, Text: "10:00 " + norm.Me + ": Always wipe greenhouse glass panels before dawn. " + filler}

	partAAnswer := `{
  "observations": [
    {
      "facet": "interaction",
      "text": "Check soil moisture before watering seedling trays.",
      "situation": "Watering seedling trays",
      "choice": "Check soil moisture first",
      "domain": "life",
      "confidence": "high",
      "scope": "Bakehouse",
      "evidence": [
        {"n": 1, "quote": "check soil moisture before watering seedling trays"}
      ],
      "impact": {
        "moment": "every_turn",
        "action": "Remind the user to inspect compost dampness first when preparing irrigation"
      }
    }
  ]
}`
	partBAnswer := `{
  "observations": [
    {
      "facet": "interaction",
      "text": "Wipe greenhouse glass panels before dawn.",
      "situation": "Morning greenhouse prep",
      "choice": "Wipe glass panels before dawn",
      "domain": "life",
      "confidence": "high",
      "scope": "HerbBed",
      "evidence": [
        {"n": 30, "quote": "wipe greenhouse glass panels before dawn"}
      ],
      "impact": {
        "moment": "every_turn",
        "action": "Schedule a morning condensation cleaning step for the conservatory roof panes"
      }
    }
  ]
}`

	failPartB := true
	partACalls := 0
	partBCalls := 0
	stubFallback := &stub.Model{}
	m := claimsTestFuncModel(func(ctx context.Context, r model.Request) (model.Response, error) {
		if r.Step != "daily" {
			return stubFallback.Complete(ctx, r)
		}
		if strings.Contains(r.User, "wipe greenhouse glass panels") {
			partBCalls++
			if failPartB {
				return model.Response{}, model.ErrUnavailable
			}
			return model.Response{Text: partBAnswer}, nil
		}
		if strings.Contains(r.User, "check soil moisture") {
			partACalls++
			return model.Response{Text: partAAnswer}, nil
		}
		return model.Response{Text: `{"observations":[]}`}, nil
	})

	c, fx := newCurator(t, m, "shadow")
	c.Src = &singleSplitChatSource{Source: fx, chatID: chatID, day: day, msgs: msgs}
	c.Live = &Live{}
	c.Cfg.Language = "en"
	c.Now = func() time.Time { return time.Date(2026, 12, 6, 22, 0, 0, 0, time.UTC) }

	// Seed pre-round group (Pantry) on both entries so rollback preservation is verified too.
	c.St.Lock()
	scPantry := []entry.Scope{{Kind: entry.ScopeProject, Name: "Pantry"}}
	id1 := c.Observe(synthGardenObsEntry("Check soil moisture before watering seedling trays.", unitRef, day, scPantry, false, nil), "pre-round")
	id2 := c.Observe(synthGardenObsEntry("Wipe greenhouse glass panels before dawn.", unitRef, day, scPantry, false, nil), "pre-round")
	if err := c.St.Save(); err != nil {
		c.St.Unlock()
		t.Fatal(err)
	}
	c.Publish()
	c.St.Unlock()

	// Pass 1: Part A succeeds, Part B hits model.ErrUnavailable -> must roll back unit's
	// reread marker, backup, and epoch (leaving no backup on disk).
	if _, err := c.RunDaily(context.Background(), day, false); err == nil {
		t.Fatal("expected Pass 1 RunDaily to pause with model unavailable error")
	}
	if partACalls != 1 || partBCalls != 1 {
		t.Fatalf("expected 1 call each for Part A and Part B in Pass 1, got A=%d B=%d", partACalls, partBCalls)
	}
	if len(c.St.S.ClaimsRereadBackups) != 0 {
		t.Fatalf("modelDown mid-unit must not leave ClaimsRereadBackups on disk: %+v", c.St.S.ClaimsRereadBackups)
	}
	if len(c.St.S.ClaimsReread) != 0 {
		t.Fatalf("modelDown mid-unit must unmark unit from ClaimsReread: %+v", c.St.S.ClaimsReread)
	}
	if !c.St.S.Entries[id2].Claims.HasUnitDay(unitRef, day) {
		t.Fatal("modelDown mid-unit must restore pre-round group on Part B entry")
	}

	// Between Pass 1 and Pass 2: inject a fast-path observation on (unitRef, day)
	// with BaseForgetEpoch == published ForgetEpoch (scope=ReadingRoom, k1) and drain it.
	epAfterPass1 := c.St.S.ForgetEpoch
	fastEntry := synthGardenObsEntry("Check soil moisture before watering seedling trays.", unitRef, day, []entry.Scope{{Kind: entry.ScopeProject, Name: "ReadingRoom"}}, false, nil)
	fastEntry.ID = id1
	fastEntry.Evidence[0].N = 2
	fastObs, rejected := buildClaimObservations(fastEntry)
	if rejected || len(fastObs) != 1 {
		t.Fatalf("buildClaimObservations fast event: len=%d rejected=%v", len(fastObs), rejected)
	}
	if _, _, err := c.St.LiveDelta().Append(store.LiveDeltaEvent{
		Kind:            store.LiveDeltaFastObserve,
		At:              "2026-12-06T22:05:00Z",
		Day:             day,
		RunID:           "fast-between-passes",
		Entry:           fastEntry,
		BaseForgetEpoch: epAfterPass1,
		ClaimObs:        fastObs,
	}); err != nil {
		t.Fatalf("LiveDelta Append: %v", err)
	}
	if _, err := c.ReplayLiveDelta(context.Background()); err != nil {
		t.Fatalf("ReplayLiveDelta: %v", err)
	}

	// Pass 2: model recovers -> Part A hits Done cache, Part B runs fresh, forget-then-insert
	// wipes the injected fast k1 (ReadingRoom) and restores only Part A (Bakehouse) + Part B (HerbBed).
	failPartB = false
	if _, err := c.RunDaily(context.Background(), day, false); err != nil {
		t.Fatalf("Pass 2 RunDaily: %v", err)
	}
	if partACalls != 1 {
		t.Fatalf("Part A should reuse cached Done without a second model call, got partACalls=%d", partACalls)
	}

	got1 := c.St.S.Entries[id1]
	if ok, why := got1.Claims.ReadableFor(got1.Evidence); !ok {
		t.Fatalf("id1 Claims not readable after resume: %s", why)
	}
	if len(got1.Claims.G) != 1 || len(got1.Claims.G[0].K.Sc) != 1 || got1.Claims.G[0].K.Sc[0].N != "bakehouse" {
		t.Fatalf("id1 after resume must hold ONLY Part A Bakehouse (not fast ReadingRoom or old Pantry), got %+v", got1.Claims.G)
	}
	got2 := c.St.S.Entries[id2]
	if ok, why := got2.Claims.ReadableFor(got2.Evidence); !ok {
		t.Fatalf("id2 Claims not readable after resume: %s", why)
	}
	if len(got2.Claims.G) != 1 || len(got2.Claims.G[0].K.Sc) != 1 || got2.Claims.G[0].K.Sc[0].N != "herbbed" {
		t.Fatalf("id2 after resume must hold ONLY Part B HerbBed, got %+v", got2.Claims.G)
	}
	if len(c.St.S.ClaimsReread) != 0 || len(c.St.S.ClaimsRereadBackups) != 0 || len(c.St.S.AuthoritativeReadEpochs) != 0 {
		t.Fatalf("round-close maps must all be empty after resume, got reread=%+v backups=%+v auth=%+v",
			c.St.S.ClaimsReread, c.St.S.ClaimsRereadBackups, c.St.S.AuthoritativeReadEpochs)
	}
}

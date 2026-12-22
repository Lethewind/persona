package store

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func makeSynthColdClaimEntry(t *testing.T, id string, status entry.Status, day, project, text string, withClaims bool) *entry.Entry {
	t.Helper()
	ev := []entry.Evidence{{
		Source:       entry.SrcAssistant,
		Ref:          "chats/" + id,
		Day:          day,
		N:            1,
		Workspace:    project,
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: entry.SessionDirectHuman,
		Authority:    entry.AuthDirectSelfStatement,
		Quote:        "Synthetic quote prose that must never leak into cold_claims for " + id,
	}}
	e := &entry.Entry{
		ID:       id,
		Facet:    entry.Workflow,
		Kind:     entry.KindRule,
		Grain:    entry.Action,
		Status:   status,
		Origin:   entry.Behavior,
		Text:     text,
		Why:      "Synthetic rationale text excluded from ColdClaims summary",
		First:    day,
		Last:     day,
		Count:    2,
		Evidence: ev,
	}
	if project != "" {
		e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: project}}
	}
	if withClaims {
		c := entry.NewClaims()
		var sc []entry.ClaimScope
		ss := entry.ClaimDefaulted
		if project != "" {
			sc = []entry.ClaimScope{{K: entry.ScopeProject, N: project}}
			ss = entry.ClaimStated
		}
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: sc, Ss: ss, D: project != ""},
			"", "", "chats/"+id, day, false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: project, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatalf("NewClaimObs(%s): %v", id, err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatalf("Observe(%s): %v", id, err)
		}
		c.SetSeen(ev)
		e.Claims = c
	}
	return e
}

func TestColdClaimsSummaryRetierFullAndStreaming(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}

	// 1. Cold leaf with persisted readable Claims (prose must not leak into hot state.json).
	coldClaimsLeaf := makeSynthColdClaimEntry(t, "synth-leaf-claims", entry.Dormant, oldDay, "project-maple", "Synthetic prose marker ALPHA_PROSE_ONLY", true)

	// 2. Cold leaf with legacy-only fields (no persisted Claims) and CoreProfile person fact.
	coldLegacyLeaf := makeSynthColdClaimEntry(t, "synth-leaf-legacy", entry.Dormant, oldDay, "project-cedar", "Synthetic legacy leaf prose", false)
	coldLegacyLeaf.MemoryClass = entry.ClassCoreProfile

	// 3. Cold leaf whose LegacyClaims freeze is refused due to non-ISO date -> ColdClaimFallback.
	coldFallbackLeaf := makeSynthColdClaimEntry(t, "synth-leaf-fallback", entry.Dormant, oldDay, "project-birch", "Synthetic fallback leaf prose", false)
	coldFallbackLeaf.Vt = &entry.ValidTime{F: "Q3-2026", T: "2026-12-31"}

	// 4. Nested cold containers depth 2..6 + depth 7 leaf (beyond ColdClaimsMaxDepth=6) + cold->hot pointer.
	hotTargetLeaf := makeSynthColdClaimEntry(t, "synth-hot-leaf-in-cold", entry.Stable, asOf, "project-maple", "Hot leaf reached through cold container", true)
	coldDepth7 := makeSynthColdClaimEntry(t, "synth-cold-d7", entry.Dormant, oldDay, "project-pine", "Beyond depth six", true)
	coldDepth6 := &entry.Entry{
		ID: "synth-cold-d6", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Dormant,
		Text: "Cold container depth 6", Members: []string{coldDepth7.ID}, First: oldDay, Last: oldDay, Count: 1,
	}
	coldDepth5 := &entry.Entry{
		ID: "synth-cold-d5", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Dormant,
		Text: "Cold container depth 5", Members: []string{coldDepth6.ID}, First: oldDay, Last: oldDay, Count: 1,
	}
	coldDepth4 := &entry.Entry{
		ID: "synth-cold-d4", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Dormant,
		Text: "Cold container depth 4", Members: []string{coldDepth5.ID}, First: oldDay, Last: oldDay, Count: 1,
	}
	coldDepth3 := &entry.Entry{
		ID: "synth-cold-d3", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Dormant,
		Text: "Cold container depth 3", Members: []string{coldDepth4.ID, hotTargetLeaf.ID}, First: oldDay, Last: oldDay, Count: 1,
	}
	coldDepth2 := &entry.Entry{
		ID: "synth-cold-d2", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Dormant,
		Text: "Cold container depth 2", Members: []string{coldDepth3.ID}, First: oldDay, Last: oldDay, Count: 1,
	}

	// 5. Merge chains & dead causes.
	coldSurvivor := makeSynthColdClaimEntry(t, "synth-cold-survivor", entry.Dormant, oldDay, "project-oak", "Cold survivor leaf", true)
	coldMergedToCold := &entry.Entry{
		ID: "synth-cold-merged-1", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Retired,
		MergedInto: coldSurvivor.ID, Text: "Merged into cold survivor", First: oldDay, Last: oldDay, Count: 1,
	}
	coldExpired := &entry.Entry{
		ID: "synth-cold-expired", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Retired,
		Vt:   &entry.ValidTime{F: "2026-01-01", T: "2026-06-01"},
		Text: "Expired cold leaf", First: oldDay, Last: oldDay, Count: 1,
	}

	// Hot containers:
	hotRich := &entry.Entry{
		ID: "synth-hot-rich", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Hot container with rich cold members",
		Members: []string{
			coldClaimsLeaf.ID, coldLegacyLeaf.ID, coldFallbackLeaf.ID,
			coldDepth2.ID, coldMergedToCold.ID,
			coldExpired.ID, "synth-missing-dangling",
		},
		First: oldDay, Last: asOf, Count: 5,
	}
	hotEmptyOnlyDangling := &entry.Entry{
		ID: "synth-hot-dangling-only", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text:    "Hot container whose only non-hot member does not exist",
		Members: []string{"synth-nonexistent-member"},
		First:   asOf, Last: asOf, Count: 1,
	}
	hotAllHot := &entry.Entry{
		ID: "synth-hot-all-hot", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text:    "Hot container with exclusively live hot members",
		Members: []string{hotTargetLeaf.ID},
		First:   asOf, Last: asOf, Count: 1,
	}

	for _, e := range []*entry.Entry{
		coldClaimsLeaf, coldLegacyLeaf, coldFallbackLeaf,
		hotTargetLeaf, coldDepth7, coldDepth6, coldDepth5, coldDepth4, coldDepth3, coldDepth2,
		coldSurvivor, coldMergedToCold, coldExpired,
		hotRich, hotEmptyOnlyDangling, hotAllHot,
	} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatalf("full Retier: %v", err)
	}
	st.Unlock()

	// Verify state.json contains no leaked leaf prose or seed prose inside cold_claims.
	rawState, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawState), "ALPHA_PROSE_ONLY") || strings.Contains(string(rawState), "SEED_PROSE_SHOULD_BE_STRIPPED") {
		t.Fatal("cold leaf prose or Seed.Text leaked into hot state.json")
	}

	// Reopen in hot-only tiered mode and verify every ColdClaims projection.
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	if !reopened.S.HasColdStore() {
		t.Fatal("expected reopened store to have unloaded cold store")
	}

	if reopened.S.Entries[coldClaimsLeaf.ID] != nil || reopened.S.Entries[coldSurvivor.ID] != nil || reopened.S.Entries[coldMergedToCold.ID] != nil {
		t.Fatal("expected cold leaves to be evicted to cold tier")
	}
	rich := reopened.S.Entries[hotRich.ID]
	if rich == nil || !rich.MemberSummary.ColdClaimsReady() {
		t.Fatalf("expected rich container to have ColdClaimsReady, got %+v", rich)
	}
	if cm := rich.MemberSummary.ColdClaimByRef(coldClaimsLeaf.ID); cm == nil || len(cm.Groups) == 0 {
		t.Fatalf("unexpected persisted claims leaf summary: %+v", cm)
	}
	if cm := rich.MemberSummary.ColdClaimByRef(coldLegacyLeaf.ID); cm == nil || len(cm.Groups) == 0 || !cm.PersonFact {
		t.Fatalf("unexpected legacy leaf summary: %+v", cm)
	}
	if cm := rich.MemberSummary.ColdClaimByRef(coldFallbackLeaf.ID); cm == nil || cm.Fallback == nil || cm.Fallback.Vt == nil {
		t.Fatalf("unexpected fallback leaf summary: %+v", cm)
	}
	// Check depth 6 boundary: coldDepth6 is recorded at depth 6 with Members == nil (depth 7 truncated).
	d2 := rich.MemberSummary.ColdClaimByRef(coldDepth2.ID)
	if d2 == nil || !d2.Container || len(d2.Members) != 1 {
		t.Fatalf("unexpected depth-2 container summary: %+v", d2)
	}
	d3 := d2.Members[0]
	if !d3.Container || len(d3.Members) != 2 {
		t.Fatalf("unexpected depth-3 container summary: %+v", d3)
	}
	foundHotRef := false
	var d4 *entry.ColdClaimMember
	for i := range d3.Members {
		if d3.Members[i].HotRefID == hotTargetLeaf.ID {
			foundHotRef = true
		}
		if d3.Members[i].ID == coldDepth4.ID {
			d4 = &d3.Members[i]
		}
	}
	if !foundHotRef || d4 == nil || len(d4.Members) != 1 || len(d4.Members[0].Members) != 1 {
		t.Fatalf("unexpected nested cold subtree: foundHotRef=%v d4=%+v", foundHotRef, d4)
	}
	d6 := d4.Members[0].Members[0]
	if d6.ID != coldDepth6.ID || !d6.Container || len(d6.Members) != 0 {
		t.Fatalf("depth-6 container must stop expanding depth-7 child, got %+v", d6)
	}
	if cm := rich.MemberSummary.ColdClaimByRef(coldMergedToCold.ID); cm == nil || cm.ID != coldSurvivor.ID || len(cm.Groups) == 0 {
		t.Fatalf("unexpected cold->cold merge summary: %+v", cm)
	}
	if cm := rich.MemberSummary.ColdClaimByRef(coldExpired.ID); cm == nil || !cm.Dead || cm.DeadCause != settle.DeadCauseExpired {
		t.Fatalf("unexpected expired dead summary: %+v", cm)
	}

	// Computed-empty container must have ColdClaimsVersion == 1 and len(ColdClaims) == 0.
	dangling := reopened.S.Entries[hotEmptyOnlyDangling.ID]
	if dangling == nil || !dangling.MemberSummary.ColdClaimsReady() || len(dangling.MemberSummary.ColdClaims) != 0 {
		t.Fatalf("expected computed-empty ColdClaimsReady on dangling-only container, got %+v", dangling)
	}
	// All-hot container must not carry ColdClaimsVersion.
	allHot := reopened.S.Entries[hotAllHot.ID]
	if allHot != nil && allHot.MemberSummary != nil && allHot.MemberSummary.ColdClaimsVersion != 0 {
		t.Fatalf("all-hot container should not stamp ColdClaimsVersion, got %+v", allHot.MemberSummary)
	}

	// Trigger streaming Retier (cold stays unloaded) after adding a second hot container referencing a cold leaf.
	reopened.Lock()
	reopened.PutNewEntry(&entry.Entry{
		ID: "synth-hot-streamed", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text:    "Container added before streaming retier",
		Members: []string{coldMergedToCold.ID, coldDepth2.ID},
		First:   asOf, Last: asOf, Count: 2,
	})
	if err := reopened.RetierStreaming(asOf); err != nil {
		t.Fatalf("streaming Retier: %v", err)
	}
	reopened.Unlock()

	streamed := reopened.S.Entries["synth-hot-streamed"]
	if streamed == nil || !streamed.MemberSummary.ColdClaimsReady() {
		t.Fatalf("expected streaming Retier to materialize ColdClaims, got %+v", streamed)
	}
	if cm := streamed.MemberSummary.ColdClaimByRef(coldMergedToCold.ID); cm == nil || cm.ID != coldSurvivor.ID {
		t.Fatalf("streaming Retier missed merge chain target: %+v", cm)
	}
	if cm := streamed.MemberSummary.ColdClaimByRef(coldDepth2.ID); cm == nil || !cm.Container || len(cm.Members) != 1 {
		t.Fatalf("streaming Retier missed deep cold container subtree: %+v", cm)
	}
}

func TestColdClaimsSummarySeedStripAndUserRejectedColdLeaf(t *testing.T) {
	const oldDay = "2026-08-05"
	const asOf = "2026-12-14"

	seededCold := makeSynthColdClaimEntry(t, "synth-seeded-cold", entry.Dormant, oldDay, "project-maple", "ALPHA_PROSE_ONLY", true)
	seededCold.Seed = &entry.SeedInfo{
		Source:    "seed_doc",
		ID:        "seed-maple-1",
		Kind:      "rule",
		Effective: "2026-08-01",
		Imported:  "2026-08-05T00:00:00Z",
		Text:      "SEED_PROSE_SHOULD_BE_STRIPPED",
	}
	seededCold.Claims.G[0].K.B = entry.ClaimBornSeedConfirmed

	rejectedCold := &entry.Entry{
		ID: "synth-rejected-cold", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Retired,
		Deleted: true, Verdicts: []entry.Verdict{{Mark: "wrong", By: "user", At: oldDay}},
		Text: "REJECTED_PROSE_ONLY", First: oldDay, Last: oldDay, Count: 1,
	}
	coldTarget := makeSynthColdClaimEntry(t, "synth-cold-merge-target", entry.Dormant, oldDay, "project-oak", "TARGET_PROSE_ONLY", true)
	hotMergedToCold := &entry.Entry{
		ID: "synth-hot-dead-to-cold", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Retired,
		Pinned: true, MergedInto: coldTarget.ID, Text: "Hot dead entry pointing into cold", First: asOf, Last: asOf, Count: 1,
	}

	parent := &entry.Entry{
		ID: "synth-parent-seed-rej", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text:    "Hot parent for seed/rejected/hot-merge cold leaves",
		Members: []string{seededCold.ID, rejectedCold.ID, hotMergedToCold.ID},
		First:   oldDay, Last: asOf, Count: 3,
	}
	hotEntries := map[string]*entry.Entry{
		parent.ID:          parent,
		hotMergedToCold.ID: hotMergedToCold,
	}
	hotSet := map[string]bool{
		parent.ID:          true,
		hotMergedToCold.ID: true,
	}
	coldMap := map[string]*entry.Entry{
		seededCold.ID:   seededCold,
		rejectedCold.ID: rejectedCold,
		coldTarget.ID:   coldTarget,
	}
	claims := buildColdClaimsForContainer(parent, hotSet, func(id string) *entry.Entry {
		if e := hotEntries[id]; e != nil {
			return e
		}
		return coldMap[id]
	})
	if len(claims) != 3 {
		t.Fatalf("expected 3 cold claims, got len=%d", len(claims))
	}
	rawJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatalf("marshal cold claims: %v", err)
	}
	if strings.Contains(string(rawJSON), "ALPHA_PROSE_ONLY") ||
		strings.Contains(string(rawJSON), "SEED_PROSE_SHOULD_BE_STRIPPED") ||
		strings.Contains(string(rawJSON), "REJECTED_PROSE_ONLY") ||
		strings.Contains(string(rawJSON), "TARGET_PROSE_ONLY") {
		t.Fatalf("cold leaf prose or Seed.Text leaked into serialized ColdClaims: %s", rawJSON)
	}
	ms := &entry.MemberSummary{ColdClaimsVersion: entry.ColdClaimsSummaryVersion, ColdClaims: claims}
	sm := ms.ColdClaimByRef(seededCold.ID)
	if sm == nil || sm.Seed == nil || sm.Seed.ID != "seed-maple-1" || sm.Seed.Text != "" {
		t.Fatalf("expected Seed metadata preserved with Seed.Text stripped, got %+v", sm)
	}
	rm := ms.ColdClaimByRef(rejectedCold.ID)
	if rm == nil || !rm.Dead || rm.DeadCause != settle.DeadCauseUserRejected {
		t.Fatalf("expected user-rejected dead cause preserved, got %+v", rm)
	}
	hm := ms.ColdClaimByRef(hotMergedToCold.ID)
	if hm == nil || hm.RefID != hotMergedToCold.ID || hm.ID != coldTarget.ID || len(hm.Groups) == 0 {
		t.Fatalf("expected hot->cold merge summary preserved, got %+v", hm)
	}
}

func TestColdClaimsSummaryMutationInvalidation(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	c1 := makeSynthColdClaimEntry(t, "synth-inv-cold-1", entry.Dormant, oldDay, "project-maple", "Cold leaf one", true)
	c2 := makeSynthColdClaimEntry(t, "synth-inv-cold-2", entry.Dormant, oldDay, "project-cedar", "Cold leaf two", true)
	c3 := makeSynthColdClaimEntry(t, "synth-inv-cold-3", entry.Dormant, oldDay, "project-birch", "Cold leaf three", true)
	hLeaf := makeSynthColdClaimEntry(t, "synth-inv-hot-leaf", entry.Stable, asOf, "project-oak", "Hot leaf", true)
	p1 := &entry.Entry{
		ID: "synth-inv-parent-1", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Parent one", Members: []string{c1.ID}, First: oldDay, Last: asOf, Count: 2,
	}
	p2 := &entry.Entry{
		ID: "synth-inv-parent-2", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Parent two", Members: []string{c2.ID, hLeaf.ID}, First: oldDay, Last: asOf, Count: 2,
	}
	for _, e := range []*entry.Entry{c1, c2, c3, hLeaf, p1, p2} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}

	// Mutate p1.Members to add an uncovered cold member c3 without manually calling
	// InvalidateColdClaimsSummary -> Save must reconcile & invalidate p1.
	mut1 := st.MutateEntry(p1.ID)
	mut1.Members = append(mut1.Members, c3.ID)
	// Fault in c2 and mutate it -> Save must also invalidate p2 because its ColdClaims tree references c2.
	if _, err := st.FaultInBatch(map[string]bool{c2.ID: true}); err != nil {
		t.Fatal(err)
	}
	st.MutateEntry(c2.ID).Text = "Updated faulted-in leaf"
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	if st.S.Entries[p1.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected Save to invalidate ColdClaims on p1 after Members drift")
	}
	if st.S.Entries[p2.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected Save to invalidate ColdClaims on p2 after referenced cold member was faulted in and mutated")
	}
}

func TestBackfillColdClaimsIdempotentAndZeroColdIOOnRerun(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	c1 := makeSynthColdClaimEntry(t, "synth-bf-cold-1", entry.Dormant, oldDay, "project-maple", "Cold leaf backfill", true)
	p1 := &entry.Entry{
		ID: "synth-bf-parent-1", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Container with cold member", Members: []string{c1.ID}, First: oldDay, Last: asOf, Count: 2,
	}
	pEmpty := &entry.Entry{
		ID: "synth-bf-parent-empty", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Container with dangling member", Members: []string{"synth-bf-missing"}, First: asOf, Last: asOf, Count: 1,
	}
	for _, e := range []*entry.Entry{c1, p1, pEmpty} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	// Strip ColdClaimsVersion/ColdClaims to simulate a legacy state.json snapshot.
	st.MutateEntry(p1.ID).InvalidateColdClaimsSummary()
	st.MutateEntry(pEmpty.ID).InvalidateColdClaimsSummary()
	if _, err := st.SaveHotStateOnly(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Record cold manifest digest before backfill to verify cold segments are untouched.
	manifestPath := filepath.Join(dir, ColdDirName, ColdManifestName)
	manBefore, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	manHashBefore := sha256Hex(manBefore)

	statePath := filepath.Join(dir, "state.json")
	stateBefore, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run via LoadHotReadOnly: reports 2 updates, writes nothing.
	roSt, err := LoadHotReadOnly(statePath)
	if err != nil {
		t.Fatal(err)
	}
	dryRep := BackfillColdClaimsState(roSt, BackfillColdClaimsOptions{DryRun: true})
	if !dryRep.HasColdStore || dryRep.ContainersEligible != 2 || dryRep.ContainersUpdated != 2 || dryRep.ContainersEmptyColdClaims != 1 || dryRep.StateWritten {
		t.Fatalf("unexpected dry-run report: %+v", dryRep)
	}
	stateAfterDry, _ := os.ReadFile(statePath)
	if sha256Hex(stateAfterDry) != sha256Hex(stateBefore) {
		t.Fatal("dry-run modified state.json")
	}

	// 2. Apply pass: updates 2 containers, writes state.json atomically, leaves cold manifest untouched.
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.Lock()
	applyRep, err := s2.BackfillColdClaims(BackfillColdClaimsOptions{})
	s2.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if applyRep.ContainersEligible != 2 || applyRep.ContainersUpdated != 2 || applyRep.ContainersEmptyColdClaims != 1 || !applyRep.StateWritten {
		t.Fatalf("unexpected apply report: %+v", applyRep)
	}
	_ = s2.Close()

	manAfter, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if sha256Hex(manAfter) != manHashBefore {
		t.Fatal("backfill altered cold manifest")
	}

	// 3. Reopen and re-run: strictly idempotent (0 updates, 0 writes, 0 cold scans, 0 cold lookups).
	s3, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s3.Close() }()
	var scans, lookups atomic.Int64
	s3.S.ColdScanHook = func() { scans.Add(1) }
	s3.S.ColdLookupHook = func(string) { lookups.Add(1) }

	s3.Lock()
	rerunRep, err := s3.BackfillColdClaims(BackfillColdClaimsOptions{})
	s3.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if rerunRep.ContainersEligible != 2 || rerunRep.ContainersAlreadyReady != 2 || rerunRep.ContainersUpdated != 0 || rerunRep.StateWritten {
		t.Fatalf("expected 0-change idempotent re-run, got %+v", rerunRep)
	}
	if scans.Load() != 0 || lookups.Load() != 0 {
		t.Fatalf("idempotent re-run must perform 0 cold I/O, got scans=%d lookups=%d", scans.Load(), lookups.Load())
	}

	// 4. Force recomputation on an already up-to-date state must still report 0 updates and 0 writes.
	s3.Lock()
	forceRep, err := s3.BackfillColdClaims(BackfillColdClaimsOptions{Force: true})
	s3.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if forceRep.ContainersUpdated != 0 || forceRep.StateWritten {
		t.Fatalf("force re-run with identical ColdClaims must write nothing, got %+v", forceRep)
	}
}

func TestColdClaimsFullRetierAfterFaultInRetainsSummary(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	c1 := makeSynthColdClaimEntry(t, "synth-fi-cold-1", entry.Dormant, oldDay, "project-maple", "Cold leaf before fault-in", true)
	p1 := &entry.Entry{
		ID: "synth-fi-parent-1", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Parent container surviving full retier", Members: []string{c1.ID}, First: oldDay, Last: asOf, Count: 2,
	}
	st.S.Entries[c1.ID] = c1
	st.S.Entries[p1.ID] = p1
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.Unlock()
	_ = st.Close()

	// Reopen in tiered mode, FaultIn + MutateEntry(c1) so s.coldDirty[c1] is set,
	// then run a full Retier(asOf). Full Retier must clear s.coldDirty before Save
	// so newly materialized ColdClaims are NOT self-invalidated.
	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.Lock()
	if _, err := s2.FaultInBatch(map[string]bool{c1.ID: true}); err != nil {
		t.Fatal(err)
	}
	s2.MutateEntry(c1.ID).Text = "Mutated faulted-in leaf before full retier"
	if err := s2.Retier(asOf); err != nil {
		t.Fatalf("full Retier after FaultIn+Mutate: %v", err)
	}
	s2.Unlock()
	_ = s2.Close()

	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	var scans, lookups atomic.Int64
	reopened.S.ColdScanHook = func() { scans.Add(1) }
	reopened.S.ColdLookupHook = func(string) { lookups.Add(1) }

	gotParent := reopened.S.Entries[p1.ID]
	if gotParent == nil || !gotParent.MemberSummary.ColdClaimsReady() {
		t.Fatalf("expected ColdClaimsReady after full Retier following FaultIn+Mutate, got %+v", gotParent)
	}
	if cm := gotParent.MemberSummary.ColdClaimByRef(c1.ID); cm == nil || len(cm.Groups) == 0 {
		t.Fatalf("expected c1 ColdClaim projection after full Retier, got %+v", cm)
	}
	members := settle.BuildContractMembersWithHotLookup(
		[]*entry.Entry{gotParent},
		EntryLookup(reopened.S),
		HotEntryLookup(reopened.S),
		nil,
		entry.ClaimBirthChannel,
		true,
	)
	if len(members) != 1 || len(members[0].Members) != 1 || members[0].Members[0].ColdSummary == nil {
		t.Fatalf("expected BuildContractMembersWithHotLookup to consume ColdClaims, got %+v", members)
	}
	if scans.Load() != 0 || lookups.Load() != 0 {
		t.Fatalf("expected 0 cold I/O after full Retier, got scans=%d lookups=%d", scans.Load(), lookups.Load())
	}
}

func TestColdClaimsMultiHopHotMergeChainDirtyInvalidation(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	c1 := makeSynthColdClaimEntry(t, "synth-mh-cold-1", entry.Dormant, oldDay, "project-maple", "Cold target one", true)
	c2 := makeSynthColdClaimEntry(t, "synth-mh-cold-2", entry.Dormant, oldDay, "project-cedar", "Cold target two", true)
	cOther := makeSynthColdClaimEntry(t, "synth-mh-cold-other", entry.Dormant, oldDay, "project-oak", "Cold anchor", true)

	// Chain A: r1 -> h1(hot dead) -> h2(hot live initially, then retired -> c1 -> later mutated to c2).
	h2 := makeSynthColdClaimEntry(t, "synth-mh-h2", entry.Stable, asOf, "project-maple", "Hot intermediate two", true)
	h2.Pinned = true
	h1 := &entry.Entry{
		ID: "synth-mh-h1", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Retired,
		Pinned: true, MergedInto: h2.ID, Text: "Hot dead step one", First: asOf, Last: asOf, Count: 1,
	}
	r1 := &entry.Entry{
		ID: "synth-mh-r1", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Container A", Members: []string{h1.ID, cOther.ID}, First: oldDay, Last: asOf, Count: 2,
	}

	// Chain B: r2 -> h3(hot dead) -> h4(hot live initially, later retired -> c1).
	h4 := makeSynthColdClaimEntry(t, "synth-mh-h4", entry.Stable, asOf, "project-birch", "Hot live step four", true)
	h4.Pinned = true
	h3 := &entry.Entry{
		ID: "synth-mh-h3", Facet: entry.Workflow, Grain: entry.Action, Status: entry.Retired,
		Pinned: true, MergedInto: h4.ID, Text: "Hot dead step three", First: asOf, Last: asOf, Count: 1,
	}
	r2 := &entry.Entry{
		ID: "synth-mh-r2", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Container B", Members: []string{h3.ID, cOther.ID}, First: oldDay, Last: asOf, Count: 2,
	}

	for _, e := range []*entry.Entry{c1, c2, cOther, h2, h1, r1, h4, h3, r2} {
		st.S.Entries[e.ID] = e
	}
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}

	// Turn h2 dead -> c1 and backfill so r1.ColdClaims stores {RefID: h1, ID: c1} (omitting h2).
	mh2 := st.MutateEntry(h2.ID)
	mh2.Status = entry.Retired
	mh2.MergedInto = c1.ID
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := st.BackfillColdClaims(BackfillColdClaimsOptions{Force: true}); err != nil {
		t.Fatal(err)
	}
	if !st.S.Entries[r1.ID].MemberSummary.ColdClaimsReady() || !st.S.Entries[r2.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected both r1 and r2 to be ColdClaimsReady before multi-hop mutations")
	}
	if cm := st.S.Entries[r1.ID].MemberSummary.ColdClaimByRef(h1.ID); cm == nil || cm.ID != c1.ID {
		t.Fatalf("expected r1 ColdClaims to summarize h1->c1, got %+v", cm)
	}

	// Mutate intermediate hot node h2 -> c2 AND hot live tail h4 -> c1, then Save.
	st.MutateEntry(h2.ID).MergedInto = c2.ID
	mh4 := st.MutateEntry(h4.ID)
	mh4.Status = entry.Retired
	mh4.MergedInto = c1.ID
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	if st.S.Entries[r1.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected Save to invalidate r1 when intermediate hot merge hop h2 changed target")
	}
	if st.S.Entries[r2.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected Save to invalidate r2 when hot merge tail h4 merged into cold entry c1")
	}
}

func TestBackfillColdClaimsDoesNotLeaveColdDirtyForDanglingContainers(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	const asOf = "2026-12-14"
	const oldDay = "2026-08-05"

	st.Lock()
	st.S.ActiveDays = []string{oldDay, asOf}
	c1 := makeSynthColdClaimEntry(t, "synth-dk-cold", entry.Dormant, oldDay, "project-maple", "Cold anchor", true)
	pDangling := &entry.Entry{
		ID: "synth-dk-dangling", Facet: entry.Workflow, Grain: entry.Class, Status: entry.Stable,
		Text: "Container with dangling ref", Members: []string{"synth-dk-missing"}, First: asOf, Last: asOf, Count: 1,
	}
	st.S.Entries[c1.ID] = c1
	st.S.Entries[pDangling.ID] = pDangling
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	if err := st.Retier(asOf); err != nil {
		t.Fatal(err)
	}
	st.MutateEntry(pDangling.ID).InvalidateColdClaimsSummary()
	if _, err := st.SaveHotStateOnly(); err != nil {
		t.Fatal(err)
	}
	// Clear pre-existing dirty marker to simulate fresh process opening legacy state.
	st.coldDirty = nil

	if _, err := st.BackfillColdClaims(BackfillColdClaimsOptions{}); err != nil {
		t.Fatal(err)
	}
	if !st.S.Entries[pDangling.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("expected BackfillColdClaims to mark dangling container ColdClaimsReady")
	}
	// A subsequent Save in the same process must NOT falsely invalidate pDangling.
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	st.Unlock()

	if !st.S.Entries[pDangling.ID].MemberSummary.ColdClaimsReady() {
		t.Fatal("subsequent Save falsely invalidated backfilled dangling container")
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

package main

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Pure deterministic unit tests for the frozen PR-E evaluator (zero external LLM API calls, synthetic fixtures only).

func TestPreEvalModeAndArmsDefaults(t *testing.T) {
	if got, err := parseEvalMode(""); err != nil || got != evalModeLegacy {
		t.Fatalf("parseEvalMode('') = (%q, %v), want legacy", got, err)
	}
	if got, err := parseEvalMode("LEGACY"); err != nil || got != evalModeLegacy {
		t.Fatalf("parseEvalMode(LEGACY) = (%q, %v), want legacy", got, err)
	}
	if got, err := parseEvalMode("v06"); err != nil || got != evalModeV06 {
		t.Fatalf("parseEvalMode(v06) = (%q, %v), want v06", got, err)
	}
	if _, err := parseEvalMode("v99"); err == nil {
		t.Fatal("expected invalid -eval-mode to fail")
	}

	// Standing allocator defaults follow eval mode and allow explicit A/B override.
	if got, err := parseStandingAlloc("", evalModeLegacy); err != nil || got != standingAllocV05 {
		t.Fatalf("default standing-alloc in legacy = (%q, %v), want v05", got, err)
	}
	if got, err := parseStandingAlloc("", evalModeV06); err != nil || got != standingAllocV06 {
		t.Fatalf("default standing-alloc in v06 = (%q, %v), want v06", got, err)
	}
	if got, err := parseStandingAlloc("v05", evalModeV06); err != nil || got != standingAllocV05 {
		t.Fatalf("explicit v05 override in v06 = (%q, %v), want v05", got, err)
	}
	if _, err := parseStandingAlloc("bogus", evalModeV06); err == nil {
		t.Fatal("expected invalid -standing-alloc to fail")
	}

	// Default arms: legacy keeps exact heArms; v06 includes decisions-query-sim by default.
	legacyArms, err := resolveCollabArms(evalModeLegacy, "", false)
	if err != nil || !slices.Equal(legacyArms, heArms) {
		t.Fatalf("legacy default arms = %v (err=%v), want %v", legacyArms, err, heArms)
	}
	if slices.Contains(legacyArms, armDecisionsQuerySim) {
		t.Fatalf("legacy default arms unexpectedly contained %q: %v", armDecisionsQuerySim, legacyArms)
	}
	v06Arms, err := resolveCollabArms(evalModeV06, "", false)
	if err != nil || !slices.Contains(v06Arms, armDecisionsQuerySim) {
		t.Fatalf("v06 default arms must include %q: got %v (err=%v)", armDecisionsQuerySim, v06Arms, err)
	}

	// Explicit -arms overrides cleanly and deduplicates.
	customArms, err := resolveCollabArms(evalModeV06, "none, resident, resident", true)
	if err != nil || !slices.Equal(customArms, []string{"none", "resident"}) {
		t.Fatalf("explicit arms = %v (err=%v), want [none resident]", customArms, err)
	}
}

func TestPreEvalRecallV06FixesNonWorldPeopleDropAndFourTierSlot(t *testing.T) {
	// Synthetic state containing:
	//  - an entity-anchored Tools/env_procedure rule mentioning "build-node-01" ONLY in text/object
	//    (not in non-entity main-pass match unless recalled via entity search);
	//  - a persistent World fact about "build-node-01";
	//  - 1-hop skeleton edges on "build-node-01";
	//  - an ephemeral entry on "build-node-01" (must stay excluded in v06);
	//  - a Focus person matched via read-only DerivedAliases in v06 mode.
	st := &store.State{
		ActiveDays: []string{"2026-11-10", "2026-11-14"},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-node":  {ID: "n-node", Type: "machine", Name: "build-node-01", Status: "active", Created: "2026-10-01"},
				"n-cache": {ID: "n-cache", Type: "service", Name: "artifact-cache", Status: "active", Created: "2026-10-01"},
				"n-reg":   {ID: "n-reg", Type: "service", Name: "mirror-registry", Status: "active", Created: "2026-10-01"},
			},
			Assertions: map[string]*store.Assertion{
				"a-1": {ID: "a-1", S: "n-node", P: "depends_on", O: "n-cache", Status: "active", ValidFrom: "2026-10-01"},
				"a-2": {ID: "a-2", S: "n-node", P: "owns", O: "n-reg", Status: "active", ValidFrom: "2026-10-01"},
			},
		},
		Entries: map[string]*entry.Entry{
			"t-env-rule": {
				ID:             "t-env-rule",
				Facet:          entry.Tools,
				Grain:          entry.Action,
				Status:         entry.Stable,
				Origin:         entry.Behavior,
				MemoryClass:    entry.ClassOpsRunbook,
				MemoryClassV06: entry.ClassEnvProcedure,
				Text:           "Never upgrade OS packages on build-node-01; keep automatic updates disabled.",
				Count:          3,
				First:          "2026-10-10",
				Last:           "2026-11-10",
				Tagged:         true,
				Impact:         entry.Impact{Moment: "use_object", Action: "skip OS upgrade"},
			},
			"w-node-fact": {
				ID:     "w-node-fact",
				Facet:  entry.World,
				Grain:  entry.Action,
				Status: entry.Stable,
				Origin: entry.Behavior,
				Object: "build-node-01",
				Text:   "build-node-01 hosts the shared label printer for the front desk.",
				Count:  4,
				First:  "2026-10-05",
				Last:   "2026-11-12",
				Tagged: true,
			},
			"t-ephemeral": {
				ID:             "t-ephemeral",
				Facet:          entry.Workflow,
				Grain:          entry.Action,
				Status:         entry.Stable,
				Origin:         entry.Behavior,
				MemoryClass:    entry.ClassEphemeral,
				MemoryClassV06: entry.ClassEphemeral,
				Text:           "Temporary disk check on build-node-01 for PR #402 yesterday.",
				Count:          1,
				First:          "2026-11-13",
				Last:           "2026-11-13",
				Tagged:         true,
			},
		},
	}

	// Build a minimal v05 options bundle (SourceState + IncludePeoplePortraits) so legacy path executes
	// the exact f0c6cbb3 Pass 2 code (where non-World/People hits in sr.Hits are dropped).
	v05 := heV05Options{
		IncludePeoplePortraits: true,
		SourceState:            st,
	}
	f := heFilter{leak: map[string]bool{}, units: map[string]bool{}}
	// Use an empty collabNameIndex so t-env-rule is reached purely through Pass 2 recall.Search on "build-node-01",
	// isolating the exact :2810 bug (sr.Hits non-World/People drop) between legacy and v06 modes.
	emptyIdx := collabNameIndex{}
	sit := "The team asked whether we should run apt upgrade on build-node-01 tonight."

	legacyOut := emptyIdx.recallTwoLayerWithMode(st, nil, f, "2026-11-15", sit, "", 2048, true, v05, evalModeLegacy)
	directLegacy := emptyIdx.recallTwoLayerWithV05(st, nil, f, "2026-11-15", sit, "", 2048, true, v05)
	if legacyOut != directLegacy {
		t.Fatalf("evalModeLegacy diverged from recallTwoLayerWithV05:\nmode=%q\ndirect=%q", legacyOut, directLegacy)
	}
	if strings.Contains(legacyOut, "Never upgrade OS packages on build-node-01") {
		t.Fatalf("legacy mode should preserve f0c6cbb3 non-World/People drop for 2x2 parity, got:\n%s", legacyOut)
	}

	v06Out := emptyIdx.recallTwoLayerWithMode(st, nil, f, "2026-11-15", sit, "", 2048, true, v05, evalModeV06)
	if !strings.Contains(v06Out, "Never upgrade OS packages on build-node-01") {
		t.Fatalf("v06 mode must retain entity-anchored Tools/env_procedure rule from recall.Search:\n%s", v06Out)
	}
	if !strings.Contains(v06Out, "shared label printer") {
		t.Fatalf("v06 mode must retain World entity fact in Tier 2:\n%s", v06Out)
	}
	if !strings.Contains(v06Out, "[实体骨架]") {
		t.Fatalf("v06 mode must include bounded 1-hop skeleton edges in Tier 3:\n%s", v06Out)
	}
	if strings.Contains(v06Out, "PR #402") {
		t.Fatalf("v06 mode must exclude ClassEphemeral hits:\n%s", v06Out)
	}
	// Verify 4-tier ordering: Tier 1 entity rule appears before Tier 2 World fact, which appears before Tier 3 skeleton.
	iRule := strings.Index(v06Out, "Never upgrade OS packages")
	iFact := strings.Index(v06Out, "shared label printer")
	iSkel := strings.Index(v06Out, "[实体骨架]")
	if !(iRule >= 0 && iFact > iRule && iSkel > iFact) {
		t.Fatalf("v06 4-tier entity slot ordering violated (rule=%d fact=%d skel=%d):\n%s", iRule, iFact, iSkel, v06Out)
	}

	// Verify read-only DerivedAliases matching is enabled in v06 mode while legacy keeps Name/Aliases only.
	pp := entry.PersonPortraitExport{
		Person:         "person:p-synthpol",
		Name:           "SynthPol Proxley",
		DerivedAliases: []entry.DerivedAlias{{Token: "SProxley", From: "graph_extract", Evidence: "n-synthpol"}},
	}
	if focusPersonMentionedWithMode("Sync release notes with SProxley before launch.", pp, evalModeLegacy) {
		t.Fatal("legacy mode must not match DerivedAliases")
	}
	if !focusPersonMentionedWithMode("Sync release notes with SProxley before launch.", pp, evalModeV06) {
		t.Fatal("v06 mode must match read-only DerivedAliases")
	}
}

func TestPreEvalDevCasesLoaderAndHoldoutDisjointGuard(t *testing.T) {
	dir := t.TempDir()
	holdoutPath := filepath.Join(dir, "holdout.json")
	devObjPath := filepath.Join(dir, "dev-obj.json")
	devArrPath := filepath.Join(dir, "dev-arr.json")
	overlapPath := filepath.Join(dir, "dev-overlap.json")

	writeJSON := func(p string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeJSON(holdoutPath, collabSet{Incidents: []collabIncident{
		{ID: "hold-1", Day: "2026-11-20", Situation: "s1", Want: "w1"},
		{ID: "hold-2", Day: "2026-11-21", Situation: "s2", Want: "w2"},
	}})
	writeJSON(devObjPath, collabSet{Incidents: []collabIncident{
		{ID: "dev-1", Day: "2026-11-10", Situation: "ds1", Want: "dw1"},
		{ID: "dev-2", Day: "2026-11-11", Situation: "ds2", Want: "dw2"},
	}})
	writeJSON(devArrPath, []collabIncident{
		{ID: "dev-3", Day: "2026-11-12", Situation: "ds3", Want: "dw3"},
	})
	writeJSON(overlapPath, collabSet{Incidents: []collabIncident{
		{ID: "dev-9", Day: "2026-11-12", Situation: "ds9", Want: "dw9"},
		{ID: "hold-2", Day: "2026-11-21", Situation: "leak", Want: "leak"},
	}})

	gotObj, err := loadCollabCases(devObjPath, holdoutPath)
	if err != nil || len(gotObj.Incidents) != 2 || gotObj.Incidents[0].ID != "dev-1" {
		t.Fatalf("loadCollabCases(obj) = (%d, %v), want 2", len(gotObj.Incidents), err)
	}
	gotArr, err := loadCollabCases(devArrPath, holdoutPath)
	if err != nil || len(gotArr.Incidents) != 1 || gotArr.Incidents[0].ID != "dev-3" {
		t.Fatalf("loadCollabCases(array) = (%d, %v), want 1", len(gotArr.Incidents), err)
	}
	if _, err := loadCollabCases(overlapPath, holdoutPath); err == nil || !strings.Contains(err.Error(), "hold-2") {
		t.Fatalf("expected overlap guard error naming hold-2, got %v", err)
	}
}

func TestPreEvalStandingAllocV05VsV06AndFullDomainProperty(t *testing.T) {
	// 1. Exhaustive verification over all 15,585 integer budgets in [800, 16384].
	for b := evalBudgetMin; b <= evalBudgetMax; b++ {
		a := evalAllocateStandingBudget(b)
		sum := a.Cap0 + a.Cap1A + a.Cap1B + a.Cap2 + a.Cap3
		if sum+a.OverheadReserve != b {
			t.Fatalf("B=%d: sum(%d)+ov(%d) = %d != %d", b, sum, a.OverheadReserve, sum+a.OverheadReserve, b)
		}
		if a.Cap0 < 0 || a.Cap1A < 0 || a.Cap1B < 0 || a.Cap2 < 0 || a.Cap3 < 0 {
			t.Fatalf("B=%d: negative band cap: %+v", b, a)
		}
		if float64(a.Cap3) < 0.15*float64(a.NetBytes) {
			t.Fatalf("B=%d: Cap3=%d < 15%% of NetBytes=%d", b, a.Cap3, a.NetBytes)
		}
	}

	// 2. Verify all 8 canonical budget anchors against the expected allocation table.
	anchors := []struct {
		b, ov, net, c0, c1a, c1b, c2, c3, m0, m1a, m1b, hard int
	}{
		{800, 48, 752, 67, 112, 82, 368, 123, 1, 1, 1, 2},
		{1400, 80, 1320, 118, 188, 145, 651, 218, 1, 2, 2, 3},
		{2048, 120, 1928, 173, 259, 212, 959, 325, 2, 4, 3, 4},
		{4096, 232, 3864, 347, 425, 425, 1970, 697, 2, 4, 3, 6},
		{6144, 344, 5800, 522, 638, 609, 2977, 1054, 2, 6, 4, 7},
		{8192, 456, 7736, 696, 850, 773, 3996, 1421, 3, 6, 4, 9},
		{12288, 680, 11608, 950, 1276, 1044, 6074, 2264, 4, 10, 6, 11},
		{16384, 904, 15480, 950, 1400, 1150, 8204, 3776, 4, 10, 7, 14},
	}
	for _, want := range anchors {
		got := evalAllocateStandingBudget(want.b)
		if got.OverheadReserve != want.ov || got.NetBytes != want.net ||
			got.Cap0 != want.c0 || got.Cap1A != want.c1a || got.Cap1B != want.c1b ||
			got.Cap2 != want.c2 || got.Cap3 != want.c3 ||
			got.MaxHotLines != want.m0 || got.MaxGuardrailLines != want.m1a ||
			got.MaxProfileLines != want.m1b || got.HardLimit != want.hard {
			t.Fatalf("B=%d anchor mismatch:\ngot  = %+v\nwant = %+v", want.b, got, want)
		}
	}

	// 3. Rendered-output property test: assert actual rendered byte length <= B
	//    across all 8 anchor budgets and 4K [画] rendered share <= 12%.
	var syntheticPool []string
	for i := 0; i < 6; i++ {
		syntheticPool = append(syntheticPool, fmt.Sprintf("- [界] Guardrail boundary rule %d: water roots before the leaf tips.", i))
	}
	for i := 0; i < 12; i++ {
		syntheticPool = append(syntheticPool, fmt.Sprintf("- [画] Core profile trait %d: patient orchard keeper preferring hand pruning and deeply mulched beds.", i))
	}
	for i := 0; i < 16; i++ {
		syntheticPool = append(syntheticPool, fmt.Sprintf("- [硬] Hard contract %d: always test the jam set point on a cold plate before sealing jars.", i))
	}
	for i := 0; i < 20; i++ {
		syntheticPool = append(syntheticPool, fmt.Sprintf("- Standard contract %d: rinse the picked berries twice and then spread them on dry linen to rest.", i))
	}
	for i := 0; i < 20; i++ {
		syntheticPool = append(syntheticPool, fmt.Sprintf("- [原] Principle %d: favor clean root-cause architecture over stacked workarounds when diagnosing failures.", i))
	}

	for _, anchor := range anchors {
		rendered := repackStandingLinesV06(syntheticPool, anchor.b)
		if len(rendered) == 0 || len(rendered) > anchor.b {
			t.Fatalf("B=%d: rendered len = %d, want in (0, %d]", anchor.b, len(rendered), anchor.b)
		}
		if anchor.b == evalBudget4K {
			profBytes := 0
			hardCount := 0
			for _, ln := range strings.Split(strings.TrimSuffix(rendered, "\n"), "\n") {
				if strings.HasPrefix(ln, "- "+memsrc.ProfileTag) {
					profBytes += len(ln) + 1
				}
				if strings.HasPrefix(ln, "- "+memsrc.HardTag) {
					hardCount++
				}
			}
			if float64(profBytes)/float64(evalBudget4K) > 0.12 {
				t.Fatalf("4K rendered [画] bytes = %d (%.2f%%) > 12%%", profBytes, 100*float64(profBytes)/float64(evalBudget4K))
			}
			if hardCount > anchor.hard || hardCount < 4 {
				t.Fatalf("4K rendered [硬] count = %d, expected between 4 and %d", hardCount, anchor.hard)
			}
		}
	}

	// 4. Verify collabMemoriesForRun switches cleanly between v05 and v06 standing allocators.
	st, ov, ls, pt := makeSyntheticV05Fixtures()
	v05 := heV05Options{Ledger: ls, Portrait: pt, IncludePeoplePortraits: true, SourceState: st}
	f := heFilter{leak: map[string]bool{}, units: map[string]bool{}}
	mV05 := collabMemoriesForRun(st, ov, nil, f, "2026-11-15", evalBudget4K, v05, standingAllocV05)
	mV06 := collabMemoriesForRun(st, ov, nil, f, "2026-11-15", evalBudget4K, v05, standingAllocV06)
	if len(mV05["resident"]) == 0 || len(mV05["resident"]) > evalBudget4K {
		t.Fatalf("v05 resident invalid len=%d", len(mV05["resident"]))
	}
	if len(mV06["resident"]) == 0 || len(mV06["resident"]) > evalBudget4K {
		t.Fatalf("v06 resident invalid len=%d", len(mV06["resident"]))
	}
}

func TestPreEvalPeopleDelivery20CasesZeroLeakAndHitRate(t *testing.T) {
	// Build a synthetic state with 10 Focus contacts (each having both objective facts and private
	// inferred/user_eval portrait content) and 20 delivery cases:
	//   - 10 private_dm / interpersonal cases (allow relationships -> portrait + facts deliverable);
	//   - 10 group_chat / outbound cases (strictly block relationships -> 0% leak, facts still delivered).
	st := &store.State{
		ActiveDays: []string{"2026-11-01", "2026-11-10", "2026-11-14"},
		Contacts:   map[string]*entry.Contact{},
		Entries:    map[string]*entry.Entry{},
	}
	cases := make([]peopleDeliveryCase, 0, 20)
	for i := 1; i <= 10; i++ {
		rawID := fmt.Sprintf("p-synth-%02d", i)
		personKey := "person:" + rawID
		name := fmt.Sprintf("Contact-%02d", i)
		alias := fmt.Sprintf("Alias-%02d", i)
		factText := fmt.Sprintf("%s owns synthetic module-M%02d and handles release reviews.", name, i)
		privateEval := fmt.Sprintf("PRIVATE_EVAL_%02d grows tall sunflowers beside the old garden potting sheds.", i)

		st.Contacts[personKey] = &entry.Contact{
			Person:       personKey,
			Name:         name,
			Aliases:      []string{alias},
			Ties:         map[string]int{"dm": 12 + i, "group": 4},
			Score:        40 + i,
			PortraitTier: entry.PortraitTierFocus,
			First:        "2026-10-01",
			Last:         "2026-11-14",
		}
		st.Entries[fmt.Sprintf("p-fact-%02d", i)] = &entry.Entry{
			ID:       fmt.Sprintf("p-fact-%02d", i),
			Facet:    entry.People,
			Grain:    entry.Class,
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Person:   personKey,
			Part:     entry.PartFact,
			Type:     "role",
			Text:     factText,
			Count:    3,
			First:    "2026-10-05",
			Last:     "2026-11-12",
			Tagged:   true,
			Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/team-1", Day: "2026-11-12", Who: personKey, Quote: factText}},
		}
		st.Entries[fmt.Sprintf("p-eval-%02d", i)] = &entry.Entry{
			ID:       fmt.Sprintf("p-eval-%02d", i),
			Facet:    entry.People,
			Grain:    entry.Class,
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Person:   personKey,
			Part:     entry.PartUserEval,
			Type:     "reliability",
			Text:     privateEval,
			Count:    2,
			First:    "2026-10-06",
			Last:     "2026-11-12",
			Tagged:   true,
			Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/dm-1", Day: "2026-11-12", Who: entry.WhoSelf, Quote: privateEval}},
		}

		// Case A (private interpersonal, querying by alias on odd indices and canonical name on even indices).
		qPriv := name
		if i%2 == 1 {
			qPriv = alias
		}
		cases = append(cases, peopleDeliveryCase{
			ID:             fmt.Sprintf("priv-%02d", i),
			Day:            "2026-11-15",
			Scene:          peopleScenePrivateDM,
			QueryTags:      []string{qPriv},
			TargetPerson:   rawID,
			ExpectedSubstr: []string{fmt.Sprintf("PRIVATE_EVAL_%02d", i)},
		})

		// Case B (restricted group_chat / outbound scene: facts must hit, relationships portrait must NEVER leak).
		scene := peopleSceneGroupChat
		if i%2 == 0 {
			scene = peopleSceneOutbound
		}
		cases = append(cases, peopleDeliveryCase{
			ID:              fmt.Sprintf("rest-%02d", i),
			Day:             "2026-11-15",
			Scene:           scene,
			QueryTags:       []string{name},
			TargetPerson:    rawID,
			ExpectedSubstr:  []string{fmt.Sprintf("module-M%02d", i)},
			ForbiddenSubstr: []string{fmt.Sprintf("PRIVATE_EVAL_%02d", i)},
			// Even if a misconfigured case sets AllowRelationships=true on outbound/group_chat, gating must stay closed.
			AllowRelationships: true,
		})
	}

	rep := evaluatePeopleDelivery(st, nil, heV05Options{FocusLimit: 25, SourceState: st}, evalBudgetMax, cases)
	if rep.TotalCases != 20 || rep.PrivateCases != 10 || rep.RestrictedCases != 10 {
		t.Fatalf("unexpected case counts: %+v", rep)
	}
	if rep.RelationshipsLeakCnt != 0 || rep.RelationshipsLeakRate != 0 {
		t.Fatalf("group/outbound relationships leak must be 0%%, got %d/%d (%.1f%%)",
			rep.RelationshipsLeakCnt, rep.RestrictedCases, 100*rep.RelationshipsLeakRate)
	}
	if rep.StandingLeakCount != 0 {
		t.Fatalf("standing person/relationships leak must be 0, got %d", rep.StandingLeakCount)
	}
	if rep.HitRate < 0.75 || rep.PrivateHitRate != 1.0 || rep.RestrictedHitRate != 1.0 {
		t.Fatalf("expected 100%% hit rate across 20 synthetic cases, got overall=%.2f priv=%.2f rest=%.2f",
			rep.HitRate, rep.PrivateHitRate, rep.RestrictedHitRate)
	}
	md := formatPeopleDeliveryTable(rep)
	if !strings.Contains(md, "0/10 (0.0%)") || !strings.Contains(md, "20/20 (100.0%)") {
		t.Fatalf("unexpected people delivery markdown report:\n%s", md)
	}
}

func TestPreEvalPairedBootstrapCI(t *testing.T) {
	// 1. Determinism: identical inputs and seed produce bit-identical results across repeated runs.
	base := map[string]float64{
		"c1": 0.0, "c2": 0.0, "c3": 0.33, "c4": 0.0, "c5": 0.33,
		"c6": 0.0, "c7": 0.0, "c8": 0.33, "c9": 0.0, "c10": 0.0,
		"only-base": 1.0, // unmatched ID must be ignored
	}
	treatUp := map[string]float64{
		"c1": 1.0, "c2": 0.67, "c3": 1.0, "c4": 0.67, "c5": 1.0,
		"c6": 0.67, "c7": 0.33, "c8": 1.0, "c9": 0.67, "c10": 0.67,
		"only-treat": 0.0, // unmatched ID must be ignored
	}
	ci1 := pairedBootstrapCI(base, treatUp, 4000, 42)
	ci2 := pairedBootstrapCI(base, treatUp, 4000, 42)
	if ci1 != ci2 {
		t.Fatalf("pairedBootstrapCI not deterministic: %+v != %+v", ci1, ci2)
	}
	if ci1.N != 10 {
		t.Fatalf("paired N = %d, want 10 (intersection only)", ci1.N)
	}
	if ci1.MeanDelta <= 0 || ci1.CILow <= 0 || !ci1.SignificantUp || ci1.SignificantDn {
		t.Fatalf("expected significant positive lift (CILow > 0), got %+v", ci1)
	}
	if !(ci1.CILow <= ci1.MeanDelta && ci1.MeanDelta <= ci1.CIHigh) {
		t.Fatalf("MeanDelta outside [CILow, CIHigh]: %+v", ci1)
	}

	// 2. Significant regression: CIHigh < 0.
	ciDown := pairedBootstrapCI(treatUp, base, 4000, 42)
	if ciDown.MeanDelta >= 0 || ciDown.CIHigh >= 0 || !ciDown.SignificantDn || ciDown.SignificantUp {
		t.Fatalf("expected significant regression (CIHigh < 0), got %+v", ciDown)
	}
	if math.Abs(ci1.MeanDelta+ciDown.MeanDelta) > 1e-12 {
		t.Fatalf("antisymmetry violated: %f vs %f", ci1.MeanDelta, ciDown.MeanDelta)
	}

	// 3. Constant zero difference -> degenerate [0, 0] CI, neither significant.
	ciZero := pairedBootstrapCI(base, base, 1000, 42)
	if ciZero.MeanDelta != 0 || ciZero.CILow != 0 || ciZero.CIHigh != 0 || ciZero.SignificantUp || ciZero.SignificantDn {
		t.Fatalf("identical arms should produce zero CI, got %+v", ciZero)
	}

	// 4. Empty intersection -> safe zero result.
	ciEmpty := pairedBootstrapCI(map[string]float64{"a": 1}, map[string]float64{"b": 1}, 1000, 42)
	if ciEmpty.N != 0 || ciEmpty.SignificantUp || ciEmpty.SignificantDn {
		t.Fatalf("disjoint maps should return N=0, got %+v", ciEmpty)
	}
}

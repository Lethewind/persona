package memsrc

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitline"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func recallWireFixture(id string, score float64) entry.ResidentLedgerItem {
	return entry.ResidentLedgerItem{
		ID:                   id,
		Kind:                 entry.LedgerKindRule,
		Scope:                "project:amber-kiln",
		Text:                 "Check the synthetic calibration log before continuing.",
		Status:               entry.LedgerStatusProposed,
		Origin:               "extracted",
		PermissionPolarity:   entry.PermissionRestrictOrVerify,
		StandingDisqualified: true,
		RecallQualified:      true,
		VisibilityTier:       int(ledger.VisibilityTier1RecallActive),
		RankScore:            score,
		BackingFacet:         string(entry.Workflow),
		Situation:            "before starting a synthetic batch",
		ScenarioTags:         []string{entry.ScenarioVerifyGate},
		CoveredIDs:           []string{"e-backing"},
	}
}

func poolEntryByID(t *testing.T, got []item, id string) *Entry {
	t.Helper()
	for i := range got {
		if got[i].x != nil && got[i].x.ID == id {
			return got[i].x
		}
	}
	t.Fatalf("pool entry %s not found", id)
	return nil
}

func TestRecallTier1WireStatusRankFacetAndSubjects(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e-backing": {
			ID:        "e-backing",
			Facet:     entry.Workflow,
			Status:    entry.Stable,
			Origin:    entry.Behavior,
			Text:      "Run amber-calibrator before the synthetic batch.",
			Object:    "amber-kiln",
			Scopes:    []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}},
			Situation: "before starting a synthetic batch",
		},
	}}
	stand := map[string]standing{
		"lr-tier-low":  {rank: 999, text: "must not capture standing"},
		"lr-tier-mid":  {rank: 998, text: "must not capture standing"},
		"lr-tier-high": {rank: 997, text: "must not capture standing"},
	}

	t.Setenv(ledger.RecallTier1Env, "1")
	got := ledgerPoolItems(st, []entry.ResidentLedgerItem{
		recallWireFixture("lr-tier-low", 0),
		recallWireFixture("lr-tier-mid", 0.5),
		recallWireFixture("lr-tier-high", 1),
	}, stand, map[string]bool{})

	wantRank := map[string]int{"lr-tier-low": 860, "lr-tier-mid": 878, "lr-tier-high": 895}
	for id, rank := range wantRank {
		e := poolEntryByID(t, got, id)
		if e.Status != "active" || e.Standing {
			t.Errorf("%s status/standing = %q/%t, want active/false", id, e.Status, e.Standing)
		}
		if e.Rank != rank {
			t.Errorf("%s rank = %d, want %d", id, e.Rank, rank)
		}
		if e.Facet != string(entry.Workflow) {
			t.Errorf("%s facet = %q, want workflow", id, e.Facet)
		}
		for _, subject := range []string{"amber-kiln", "scope:project:amber-kiln", "amber-calibrator", "验收", "verify"} {
			if !slices.Contains(e.Subjects, subject) {
				t.Errorf("%s subjects %v missing %q", id, e.Subjects, subject)
			}
		}
	}

	t.Setenv(ledger.RecallTier1Env, "0")
	legacy := ledgerPoolItems(st, []entry.ResidentLedgerItem{recallWireFixture("lr-tier-low", 0)}, nil, map[string]bool{})
	e := poolEntryByID(t, legacy, "lr-tier-low")
	if e.Status != "candidate" || e.Rank != 910 || e.Facet != string(entry.Interaction) || e.Standing {
		t.Fatalf("switch-off legacy wire projection = %+v", e)
	}
	if slices.Contains(e.Subjects, "amber-calibrator") {
		t.Fatalf("switch-off inherited backing subjects changed legacy output: %v", e.Subjects)
	}
}

func TestStandingWireEntryBytesAreUnchangedByRecallTier(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	active := entry.ResidentLedgerItem{
		ID:                 "lr-fixed-standing",
		Kind:               entry.LedgerKindRule,
		Scope:              "global",
		Text:               "Verify the synthetic standing fixture.",
		Status:             entry.LedgerStatusActive,
		Origin:             "user_authored",
		ConfirmedBy:        "user",
		PermissionPolarity: entry.PermissionRestrictOrVerify,
		VisibilityTier:     int(ledger.VisibilityTier2StandingCandidate),
		Subjects:           []string{"synthetic-standing"},
	}
	stand := map[string]standing{"lr-fixed-standing": {rank: 981, text: "Verify the synthetic standing fixture."}}

	marshalStanding := func() []byte {
		got := ledgerPoolItems(st, []entry.ResidentLedgerItem{active}, stand, map[string]bool{})
		e := poolEntryByID(t, got, active.ID)
		if !e.Standing || e.Rank != 981 {
			t.Fatalf("active rule did not keep its standing winner: %+v", e)
		}
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	t.Setenv(ledger.RecallTier1Env, "0")
	off := marshalStanding()
	t.Setenv(ledger.RecallTier1Env, "1")
	on := marshalStanding()
	if string(off) != string(on) {
		t.Fatalf("standing wire bytes changed:\noff=%s\non =%s", off, on)
	}
}

func TestStableBehaviorRecallRankAndSubjectExtraction(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	work := &entry.Entry{
		ID:     "e-stable-work",
		Facet:  entry.Workflow,
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "Run amber-calibrator before the synthetic batch.",
		Object: "",
		Scopes: nil,
		Impact: entry.Impact{Moment: "task_start", Action: "prepare the synthetic batch"},
	}
	world := &entry.Entry{
		ID:     "e-stable-world",
		Facet:  entry.World,
		Type:   "evaluation",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Text:   "The synthetic evaluation selects amber-analyzer for the next batch.",
	}
	st.Entries[work.ID] = work
	st.Entries[world.ID] = world

	t.Setenv(ledger.RecallTier1Env, "0")
	workRankOff := RankAsOf(work, "2026-12-12")
	worldRankOff := RankAsOf(world, "2026-12-12")
	workSubjectsOff := Subjects(st, work)
	if slices.Contains(workSubjectsOff, "amber-calibrator") {
		t.Fatalf("legacy subjects unexpectedly contain new identifier extraction: %v", workSubjectsOff)
	}

	t.Setenv(ledger.RecallTier1Env, "1")
	if got := RankAsOf(work, "2026-12-12"); got < 720 {
		t.Errorf("stable workflow rank = %d, want >= 720 (legacy %d)", got, workRankOff)
	}
	if got := RankAsOf(world, "2026-12-12"); got < 620 {
		t.Errorf("substantive world rank = %d, want >= 620 (legacy %d)", got, worldRankOff)
	}
	workSubjects := Subjects(st, work)
	if !slices.Contains(workSubjects, "amber-calibrator") {
		t.Errorf("stable workflow subjects %v missing extracted identifier", workSubjects)
	}
	if standingSubjects := subjects(st, work, false); !slices.Equal(standingSubjects, workSubjectsOff) {
		t.Errorf("standing L0 subjects changed: off=%v on=%v", workSubjectsOff, standingSubjects)
	}
	worldSubjects := Subjects(st, world)
	if !slices.Contains(worldSubjects, "amber-analyzer") {
		t.Errorf("substantive world subjects %v missing extracted identifier", worldSubjects)
	}
}

func highRankCoveredFixture(id string) *entry.Entry {
	return &entry.Entry{
		ID:       id,
		Facet:    entry.Workflow,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Text:     "Verify the synthetic durable fixture before delivery.",
		Count:    50,
		Kinds:    []string{"S1", "S2", "S3"},
		Scopes:   []entry.Scope{{Kind: entry.ScopeGlobal}, {Kind: entry.ScopeGlobal}, {Kind: entry.ScopeGlobal}},
		Flags:    []string{"durable"},
		Verdicts: []entry.Verdict{{By: "user", Mark: "right"}},
	}
}

func TestCoveredL0CapIncludesProposedActiveAndHardRules(t *testing.T) {
	t.Setenv(ledger.RecallTier1Env, "1")
	st := &store.State{Entries: map[string]*entry.Entry{}}
	ids := []string{"e-covered-proposed", "e-covered-active", "e-covered-hard", "e-uncovered-high"}
	for _, id := range ids {
		st.Entries[id] = highRankCoveredFixture(id)
	}
	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{
		{
			ID: "lr-covered-proposed", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusProposed,
			Text: "Verify the synthetic proposed representative.", RecallQualified: true,
			VisibilityTier: int(ledger.VisibilityTier1RecallActive), CoveredIDs: []string{ids[0]},
		},
		{
			ID: "lr-covered-active", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusActive,
			Text: "Verify the synthetic active representative.", CoveredIDs: []string{ids[1]},
		},
		{
			ID: "lr-covered-hard", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Text: "Verify the synthetic hard representative.", HardReason: "user_confirmed",
			CoveredIDs: []string{ids[2]},
		},
	}}}
	base := buildPoolBase(st, nil, extras, false, "2026-12-12", "", false, nil, nil, false)
	rankByID := map[string]int32{}
	for _, ci := range base.items {
		if ci.e != nil {
			rankByID[ci.e.ID] = ci.rank
		}
	}
	for _, id := range ids[:3] {
		if rankByID[id] > 600 {
			t.Errorf("covered L0 %s rank = %d, want <= 600", id, rankByID[id])
		}
	}
	if rankByID[ids[3]] <= 600 {
		t.Fatalf("uncovered high-rank fixture rank = %d; test cannot prove selective cap", rankByID[ids[3]])
	}

	page, _, err := PageWith(st, nil, extras, Params{Contribution: "memory", Limit: 500, ResidentBytes: 64, AsOfDay: "2026-12-12"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids[:3] {
		var found *Entry
		for i := range page.Entries {
			if page.Entries[i].ID == id {
				found = &page.Entries[i]
				break
			}
		}
		if found == nil {
			t.Errorf("covered L0 %s missing from page", id)
			continue
		}
		if found.Standing {
			t.Errorf("covered L0 %s unexpectedly became a standing test winner", id)
		}
		if found.Rank > 600 {
			t.Errorf("page L0 %s rank = %d, want <= 600", id, found.Rank)
		}
	}
}

func pageEntryByID(entries []Entry, id string) *Entry {
	for i := range entries {
		if entries[i].ID == id {
			return &entries[i]
		}
	}
	return nil
}

func TestPagePoolCacheInvalidatesWhenRecallTierChanges(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	for i := 0; i < 70; i++ {
		id := fmt.Sprintf("e-cache-fill-%03d", i)
		st.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Status: entry.Stable, Origin: entry.Behavior,
			Text: "Synthetic filler entry for deterministic cache coverage.",
		}
	}
	extras := []Extra{{LedgerItems: []entry.ResidentLedgerItem{{
		ID: "lr-cache-tier", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusProposed,
		Scope: "project:amber-kiln", Text: "Verify the synthetic cache fixture.",
		RecallQualified: true, VisibilityTier: int(ledger.VisibilityTier1RecallActive),
		BackingFacet: string(entry.Workflow), ScenarioTags: []string{entry.ScenarioVerifyGate},
		StandingDisqualified: true,
	}}}}
	params := Params{Contribution: "memory", Limit: 500, AsOfDay: "2026-12-12", ExtrasGen: 1}

	t.Setenv(ledger.RecallTier1Env, "0")
	baseKeyOff := makePoolBaseKey(st, nil, extras, "2026-12-12")
	fastKeyOff := makePoolFastKey(st, nil, extras, 1, false, "2026-12-12", "", false, "", false, "")
	off, _, err := PageWith(st, nil, extras, params)
	if err != nil {
		t.Fatal(err)
	}
	offEntry := pageEntryByID(off.Entries, "lr-cache-tier")
	if offEntry == nil || offEntry.Status != "candidate" {
		t.Fatalf("off cache entry = %+v", offEntry)
	}

	t.Setenv(ledger.RecallTier1Env, "1")
	baseKeyOn := makePoolBaseKey(st, nil, extras, "2026-12-12")
	fastKeyOn := makePoolFastKey(st, nil, extras, 1, false, "2026-12-12", "", false, "", false, "")
	if baseKeyOff == baseKeyOn || fastKeyOff == fastKeyOn {
		t.Fatal("pool cache keys do not include the recall rollout state")
	}
	on, _, err := PageWith(st, nil, extras, params)
	if err != nil {
		t.Fatal(err)
	}
	onEntry := pageEntryByID(on.Entries, "lr-cache-tier")
	if onEntry == nil || onEntry.Status != "active" || onEntry.Facet != string(entry.Workflow) {
		t.Fatalf("on cache entry = %+v", onEntry)
	}
	if !slices.Contains(onEntry.Subjects, "verify") {
		t.Fatalf("on cache subjects %v missing scenario word", onEntry.Subjects)
	}
}

func TestUnifiedRecallRendersInheritedSituationExceptForHotWinners(t *testing.T) {
	t.Setenv(ledger.RecallTier1Env, "1")
	st := &store.State{Entries: map[string]*entry.Entry{}}
	base := entry.ResidentLedgerItem{
		Kind: entry.LedgerKindRule, Status: entry.LedgerStatusProposed,
		Text: "Verify the synthetic handoff fixture.", RecallQualified: true,
		VisibilityTier: int(ledger.VisibilityTier1RecallActive),
	}
	withSituation := base
	withSituation.ID = "lr-unified-situation"
	withSituation.Situation = "before the synthetic handoff"
	hot := base
	hot.ID = "lr-unified-hot"
	hot.Situation = "hot-only situation must stay out"
	hot.HotSlotEligible = true
	got := ledgerPoolItemsWithUnified(st, []entry.ResidentLedgerItem{withSituation, hot}, nil, map[string]bool{},
		true, exitline.Options{Lang: "en"}, "2026-12-12", nil, nil, false, false)
	sitEntry := poolEntryByID(t, got, withSituation.ID)
	if !strings.Contains(strings.ToLower(sitEntry.Text), "before the synthetic handoff") {
		t.Errorf("unified text %q missing inherited situation", sitEntry.Text)
	}
	hotEntry := poolEntryByID(t, got, hot.ID)
	if strings.Contains(strings.ToLower(hotEntry.Text), "hot-only situation") {
		t.Errorf("hot-slot unified text %q injected recall situation", hotEntry.Text)
	}
}

func TestMultiBackingSubjectsKeepScenarioAndProjectScope(t *testing.T) {
	t.Setenv(ledger.RecallTier1Env, "1")
	st := &store.State{Entries: map[string]*entry.Entry{}}
	covered := make([]string, 0, 20)
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("e-multi-backing-%02d", i)
		covered = append(covered, id)
		scopes := []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}}
		if i == 19 {
			scopes = append(scopes, entry.Scope{Kind: entry.ScopeProject, Name: "global"})
		}
		st.Entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Status: entry.Stable, Origin: entry.Behavior,
			Text:   "Synthetic backing evidence for subject projection.",
			Object: fmt.Sprintf("synthetic-object-%02d", i), Scopes: scopes,
		}
	}
	r := entry.ResidentLedgerItem{
		ID: "lr-multi-backing", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusProposed,
		Scope: "project:amber-kiln", Text: "Check the synthetic fixture.",
		RecallQualified: true, VisibilityTier: int(ledger.VisibilityTier1RecallActive),
		ScenarioTags: []string{entry.ScenarioVerifyGate}, CoveredIDs: covered,
	}
	got := ledgerPoolItems(st, []entry.ResidentLedgerItem{r}, nil, map[string]bool{})
	e := poolEntryByID(t, got, r.ID)
	if len(e.Subjects) > MaxSubjects {
		t.Fatalf("subject count = %d, want <= %d", len(e.Subjects), MaxSubjects)
	}
	for _, want := range []string{"验收", "检查", "verify", "scope:project:amber-kiln"} {
		if !slices.Contains(e.Subjects, want) {
			t.Errorf("multi-backing subjects %v missing %q", e.Subjects, want)
		}
	}
	if slices.Contains(e.Subjects, "scope:project:global") {
		t.Errorf("multi-backing subjects leaked a global project marker: %v", e.Subjects)
	}
}

func TestBand0StandingWireActiveAndTier1RankBounds(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	band0 := entry.ResidentLedgerItem{
		ID:                   "lr-band0-hot",
		Kind:                 entry.LedgerKindRule,
		Scope:                "global",
		Text:                 "Verify copper-loom safety latch before starting.",
		Status:               entry.LedgerStatusProposed,
		Origin:               "extracted",
		PermissionPolarity:   entry.PermissionRestrictOrVerify,
		StandingDisqualified: true,
		HotSlotEligible:      true,
		RecallQualified:      true,
		VisibilityTier:       int(ledger.VisibilityTier1RecallActive),
	}
	tier1Max := recallWireFixture("lr-tier1-max", 1.0)
	hardRule := entry.ResidentLedgerItem{
		ID: "lr-hard", Kind: entry.LedgerKindRule, Scope: "global",
		Text: "Never skip amber-kiln venting.", Status: entry.LedgerStatusHard,
		HardReason: "user_confirmed", PermissionPolarity: entry.PermissionRestrictOrVerify,
	}
	guardrail := entry.ResidentLedgerItem{
		ID: "lg-guard", Kind: entry.LedgerKindGuardrail, Scope: "global",
		Text: "Do not equate quiet copper-loom telemetry with idle state.", Status: entry.LedgerStatusActive,
		GuardrailExempt: true, PermissionPolarity: entry.PermissionNeutral,
	}
	activeRule := entry.ResidentLedgerItem{
		ID: "lr-active", Kind: entry.LedgerKindRule, Scope: "global",
		Text: "Log amber-kiln batch weights before sealing.", Status: entry.LedgerStatusActive,
		ConfirmedBy: "user", PermissionPolarity: entry.PermissionNeutral,
	}

	stand := map[string]standing{
		band0.ID: {rank: 991, text: band0.Text},
	}
	got := ledgerPoolItems(st, []entry.ResidentLedgerItem{band0, tier1Max, hardRule, guardrail, activeRule}, stand, map[string]bool{})

	b0 := poolEntryByID(t, got, band0.ID)
	if !b0.Standing || b0.Status != "active" {
		t.Fatalf("Band 0 standing wire entry = %+v, want Standing=true Status=active", b0)
	}
	t1 := poolEntryByID(t, got, tier1Max.ID)
	h := poolEntryByID(t, got, hardRule.ID)
	g := poolEntryByID(t, got, guardrail.ID)
	a := poolEntryByID(t, got, activeRule.ID)
	if t1.Standing || t1.Status != "active" || t1.Rank < 860 || t1.Rank > 895 {
		t.Fatalf("Tier 1 wire entry = %+v, want Standing=false Status=active Rank in 860..895", t1)
	}
	if !(t1.Rank < a.Rank && a.Rank < g.Rank && g.Rank < h.Rank) {
		t.Fatalf("unexpected rank ordering: tier1=%d active=%d guardrail=%d hard=%d", t1.Rank, a.Rank, g.Rank, h.Rank)
	}

	t.Setenv(ledger.RecallTier1Env, "off")
	offGot := ledgerPoolItems(st, []entry.ResidentLedgerItem{band0, tier1Max}, stand, map[string]bool{})
	if b0Off := poolEntryByID(t, offGot, band0.ID); !b0Off.Standing || b0Off.Status != "active" {
		t.Fatalf("Band 0 standing wire entry with switch off = %+v, want Standing=true Status=active", b0Off)
	}
	if t1Off := poolEntryByID(t, offGot, tier1Max.ID); t1Off.Status != "candidate" || t1Off.Standing {
		t.Fatalf("Tier 1 entry with switch off = %+v, want Status=candidate Standing=false", t1Off)
	}
}

func TestSubstantiveWorldBehaviorObjectBoostAndExpiredExclusion(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	worldObj := &entry.Entry{
		ID:     "e-world-obj",
		Facet:  entry.World,
		Type:   "fact",
		Status: entry.Stable,
		Origin: entry.Behavior,
		Object: "copper-loom",
		Text:   "Use copper-loom calibration gauge for amber-kiln runs.",
		Impact: entry.Impact{Object: "amber-kiln"},
	}
	expiredWork := &entry.Entry{
		ID:      "e-expired-work",
		Facet:   entry.Workflow,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		ValidTo: "2026-11-01",
		Text:    "Obsolete workflow step for copper-loom.",
	}
	st.Entries[worldObj.ID] = worldObj
	st.Entries[expiredWork.ID] = expiredWork

	if got := RankAsOf(worldObj, "2026-12-12"); got < 620 {
		t.Errorf("substantive behavior world entry rank = %d, want >= 620", got)
	}
	if subjs := Subjects(st, worldObj); !slices.Contains(subjs, "copper-loom") || !slices.Contains(subjs, "amber-kiln") {
		t.Errorf("substantive behavior world subjects = %v, missing object identifiers", subjs)
	}
	if got := RankAsOf(expiredWork, "2026-12-12"); got >= 720 {
		t.Errorf("expired workflow entry rank = %d, must not receive stable recall boost", got)
	}
}

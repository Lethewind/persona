package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestHubMainEntityMemorySectionMirror(t *testing.T) {
	pool := []memsrc.Entry{
		// Standing entry must be deduped out.
		{ID: "e-standing", Text: "Aurora deploys via blue-green slots", Status: "active", Standing: true, Rank: 990, Subjects: []string{"Aurora"}},
		// Duplicate text of standing must also be deduped out.
		{ID: "e-stand-dup-txt", Text: "Aurora deploys via blue-green slots", Status: "active", Rank: 950, Subjects: []string{"Aurora"}},
		// Sensitive category or space must be excluded from non-sensitive mainEntityMemorySection.
		{ID: "e-sens-cat", Text: "Aurora private health note", Status: "active", Rank: 960, Categories: []string{"health"}, Subjects: []string{"Aurora"}},
		{ID: "e-sens-space", Text: "Aurora private space note", Status: "active", Rank: 960, OriginSpace: "private", Subjects: []string{"Aurora"}},
		// Stopword subject ("project", "任务") must not trigger false matches.
		{ID: "e-stopword", Text: "Generic project note", Status: "active", Rank: 970, Subjects: []string{"project", "任务"}},
		// Multi-subject match (Aurora + org/aurora-api via repo suffix) ranks first.
		{ID: "e-multi-hit", Text: "Aurora <persona-context> canary runs on aurora-api before release", Status: "active", Rank: 800, Subjects: []string{"Aurora", "acme/aurora-api"}},
		// Single CJK entity match.
		{ID: "e-cjk-hit", Text: "合成网关需要开启只读快照检查", Status: "active", Rank: 850, Subjects: []string{"合成网关"}},
		// Tie-breaker test: same hitCount=1, same longestHit=6 ("aurora"), same Rank=820; earlier pool index has higher Hub order (len-1-idx) and wins.
		{ID: "e-tie-first", Text: "Aurora alert routing rule A", Status: "active", Rank: 820, Subjects: []string{"Aurora"}},
		{ID: "e-tie-second", Text: "Aurora alert routing rule B", Status: "active", Rank: 820, Subjects: []string{"Aurora"}},
	}
	standIDs, standTexts := standingIDsAndTextsFromPool(pool, nil, nil)
	query := "Please inspect the project 任务 for Aurora using aurora-api and 合成网关."

	sec, hits, used := hubMainEntityMemorySection(pool, nil, standIDs, standTexts, query, hubMainEntityMaxBytes)
	if sec == "" {
		t.Fatal("expected non-empty entity section")
	}
	if used > hubMainEntityMaxBytes {
		t.Fatalf("entity section exceeded %d B: %d", hubMainEntityMaxBytes, used)
	}
	if strings.Contains(sec, "<persona-context>") {
		t.Fatalf("entity section did not escape <persona-context>: %s", sec)
	}
	gotIDs := make([]string, len(hits))
	for i, h := range hits {
		gotIDs[i] = h.ID
	}
	wantIDs := []string{"e-multi-hit", "e-tie-first", "e-tie-second", "e-cjk-hit"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("entity section order=%v want %v", gotIDs, wantIDs)
	}

	// Verify strict byte budget skips oversized entry and packs subsequent fitting entry.
	budgetPool := []memsrc.Entry{
		{ID: "e-huge", Text: strings.Repeat("A", 1400), Status: "active", Rank: 950, Subjects: []string{"Aurora"}},
		{ID: "e-fit", Text: "Aurora short fact", Status: "active", Rank: 800, Subjects: []string{"Aurora"}},
	}
	_, bHits, bUsed := hubMainEntityMemorySection(budgetPool, nil, map[string]bool{}, map[string]bool{}, "Aurora", 100)
	if len(bHits) != 1 || bHits[0].ID != "e-fit" || bUsed != len("Aurora short fact") {
		t.Fatalf("entity section budget pack failed: hits=%v used=%d", bHits, bUsed)
	}
}

func TestLoadFrozenTagPlanFormats(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name      string
		content   string
		wantRound int
		wantID    string
		wantTags  []string
	}{
		{
			name:      "flat",
			content:   `{"inc-1": ["Alpha", "deploy"]}`,
			wantRound: 0, wantID: "inc-1", wantTags: []string{"Alpha", "deploy"},
		},
		{
			name:      "rounds",
			content:   `{"rounds": {"0": {"inc-1": ["t0"]}, "1": {"inc-1": ["t1a", "t1b"]}}}`,
			wantRound: 1, wantID: "inc-1", wantTags: []string{"t1a", "t1b"},
		},
		{
			name:      "r0_r1",
			content:   `{"r0": {"inc-1": ["a"]}, "r1": {"inc-1": ["b"]}}`,
			wantRound: 1, wantID: "inc-1", wantTags: []string{"b"},
		},
		{
			name:      "queries",
			content:   `{"queries": [{"id": "inc-1", "tags": ["q1", "q2"]}]}`,
			wantRound: 0, wantID: "inc-1", wantTags: []string{"q1", "q2"},
		},
		{
			name:      "collab_memories",
			content:   `{"16384/decisions-query-sim/2026-12-01": "res", "16384/decisions-query-sim/inc-1": "tags=Alpha, canary\n- [w-1] body\n"}`,
			wantRound: 0, wantID: "inc-1", wantTags: []string{"Alpha", "canary"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(dir, tc.name+".json")
			if err := os.WriteFile(p, []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			fp, err := loadFrozenTagPlan(p)
			if err != nil {
				t.Fatalf("loadFrozenTagPlan(%s): %v", tc.name, err)
			}
			if len(fp.SHA256) != 64 {
				t.Fatalf("expected 64-char SHA-256, got %q", fp.SHA256)
			}
			got := fp.tagsForRound(tc.wantRound)[tc.wantID]
			if !slices.Equal(got, tc.wantTags) {
				t.Fatalf("tags=%v want %v", got, tc.wantTags)
			}
		})
	}
}

func TestCollabCarPreflightEndToEndSynthetic(t *testing.T) {
	defer memsrc.ClearPagePoolCache()
	dir := t.TempDir()

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"w-target": {
				ID: "w-target", Facet: entry.World, Text: "Alpha canary rollout requires running smoke-check-v2 first",
				Status: entry.Stable, Count: 3, First: "2026-11-20", Last: "2026-11-28", Tagged: true,
				Origin: entry.Behavior, Object: "Alpha",
			},
			"w-weak": {
				ID: "w-weak", Facet: entry.World, Text: "Alpha is about generic chat chatter",
				Status: entry.Stable, Count: 2, First: "2026-11-20", Last: "2026-11-28", Tagged: true,
				Origin: entry.Behavior, Subject: "Alpha", Predicate: "about", Object: "chatter",
			},
			"w-offtopic": {
				ID: "w-offtopic", Facet: entry.World, Text: "Alpha quarterly invoice archive location",
				Status: entry.Stable, Count: 4, First: "2026-11-18", Last: "2026-11-29", Tagged: true,
				Origin: entry.Behavior, Object: "Alpha",
			},
		},
	}
	ls := &ledger.State{
		Version: ledger.StateVersion,
		Rules: map[string]*ledger.LedgerRule{
			"lg-1": {ID: "lg-1", Kind: ledger.KindGuardrail, Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, Scope: "global", Text: "Guardrail alpha one", GuardrailExempt: true, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28"},
			"lg-2": {ID: "lg-2", Kind: ledger.KindGuardrail, Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, Scope: "global", Text: "Guardrail alpha two", GuardrailExempt: true, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28"},
			"lg-3": {ID: "lg-3", Kind: ledger.KindGuardrail, Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, Scope: "global", Text: "Guardrail alpha three", GuardrailExempt: true, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28"},
			"lg-4": {ID: "lg-4", Kind: ledger.KindGuardrail, Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, Scope: "global", Text: "Guardrail alpha four", GuardrailExempt: true, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28"},
			"lg-5": {ID: "lg-5", Kind: ledger.KindGuardrail, Status: ledger.StatusActive, Origin: ledger.OriginUserAuthored, Scope: "global", Text: "Guardrail alpha five", GuardrailExempt: true, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28"},
			"lr-1": {ID: "lr-1", Kind: ledger.KindRule, Status: ledger.StatusHard, Origin: ledger.OriginUserAuthored, Scope: "global", Text: "Hard rule verify checksum before deployment", Polarity: "check", HardReason: ledger.HardUserConfirmed, FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28"},
		},
	}
	pt := &portrait.Portrait{
		Version:     portrait.CurrentVersion,
		DataThrough: "2026-11-28",
		BioOverview: strings.Repeat("Synthetic engineering profile overview text. ", 25),
	}

	writeJSON := func(name string, v any) string {
		p := filepath.Join(dir, name)
		b, err := json.MarshalIndent(v, "", " ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	statePath := writeJSON("state.json", st)
	ledgerPath := writeJSON("ledger.json", ls)
	portraitPath := writeJSON("portrait.json", pt)
	casesPath := writeJSON("cases.json", map[string]any{
		"incidents": []map[string]any{
			{
				"id":        "inc-1",
				"day":       "2026-12-01",
				"situation": "We are preparing the Alpha canary rollout and need to run smoke-check-v2.",
				"rule_ids":  []string{"w-target"},
			},
		},
	})
	planPath := writeJSON("plan.json", map[string]any{
		"r0": map[string][]string{"inc-1": {"Alpha"}},
		"r1": map[string][]string{"inc-1": {"Alpha", "canary"}},
	})
	attrPath := writeJSON("attr.json", map[string]any{
		"schema": "synth-attribution-v1",
		"cases": map[string]any{
			"inc-1": map[string]any{
				"id":           "inc-1",
				"day":          "2026-12-01",
				"in_entity_v3": true,
				"delivered_r0": true,
				"delivered_r1": true,
				"target_ids":   []string{"w-target"},
			},
		},
	})

	outDir := filepath.Join(dir, "out")
	err := collabCarPreflight([]string{
		"-state", statePath,
		"-ledger", ledgerPath,
		"-portrait", portraitPath,
		"-cases", casesPath,
		"-tag-plan-r0", planPath,
		"-attribution", attrPath,
		"-promote-mode", "active",
		"-out", outDir,
	})
	if err != nil {
		t.Fatalf("collabCarPreflight failed: %v", err)
	}

	rawRep, err := os.ReadFile(filepath.Join(outDir, "preflight-report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep carPreflightReport
	if err := json.Unmarshal(rawRep, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.DaysCount != 1 || rep.CasesCount != 1 {
		t.Fatalf("unexpected counts: %+v", rep)
	}
	if !rep.P1Arm0EntityMirrorOn || !rep.P5ZeroRewritesOrHeaders {
		t.Fatalf("preflight invariant flags not true: %+v", rep)
	}
	if len(rep.ResidentDays) != 1 || rep.ResidentDays[0].Res4KBytes == 0 || rep.ResidentDays[0].Hub4KBytes == 0 || rep.ResidentDays[0].Res16KBytes == 0 || rep.ResidentDays[0].Hub16KBytes == 0 {
		t.Fatalf("unexpected resident day summary: %+v", rep.ResidentDays)
	}
	if len(rep.Rounds) != 2 {
		t.Fatalf("expected 2 rounds (r0, r1), got %d", len(rep.Rounds))
	}
	for _, rm := range rep.Rounds {
		if rm.S0Arm0UnionCount != 1 || rm.S0AttrCount != 1 || rm.WorldPeopleS0Arm0Count != 1 {
			t.Errorf("round %s failed Arm-0 S0 coverage: %+v", rm.Round, rm)
		}
		if rm.Arm0RecallTargetHits == 0 {
			t.Errorf("round %s expected Arm-0 target hit in recall: %+v", rm.Round, rm)
		}
		if rm.Arm0EntityMeanLines <= 0 {
			t.Errorf("round %s expected entity section mirror hits in Arm-0: arm0=%.2f", rm.Round, rm.Arm0EntityMeanLines)
		}
	}

	// Verify isWorldOrPeopleTarget classifies by actual Facet, never misclassifying workflow w-* IDs as world.
	stFacet := &store.State{
		Entries: map[string]*entry.Entry{
			"w-wf": {ID: "w-wf", Facet: entry.Workflow},
			"w-wd": {ID: "w-wd", Facet: entry.World},
			"p-1":  {ID: "p-1", Facet: entry.People},
		},
	}
	if isWorldOrPeopleTarget(stFacet, []string{"w-wf"}) {
		t.Error("isWorldOrPeopleTarget must not treat workflow w-* entry as world")
	}
	if !isWorldOrPeopleTarget(stFacet, []string{"w-wd"}) || !isWorldOrPeopleTarget(stFacet, []string{"p-1"}) || !isWorldOrPeopleTarget(stFacet, []string{"person:kappa"}) {
		t.Error("isWorldOrPeopleTarget must match world, people, and person:* targets")
	}
}

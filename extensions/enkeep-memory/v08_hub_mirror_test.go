package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestV08HubParity_TurnLedgerConcurrent8WayRace verifies concurrent turn-ledger isolation:
// 8 concurrent decisions_query calls on the same session under -race produce 0 duplicate IDs
// while every call retains the full 3,072 B budget.
func TestV08HubParity_TurnLedgerConcurrent8WayRace(t *testing.T) {
	pool := make([]memsrc.Entry, 0, 24)
	for i := 1; i <= 24; i++ {
		pool = append(pool, memsrc.Entry{
			ID:       fmt.Sprintf("conc-%02d", i),
			Text:     fmt.Sprintf("Estuary buoy telemetry calibration rule %02d (%s)", i, strings.Repeat("k", 240)),
			Status:   "active",
			Rank:     900 - i*5,
			Subjects: []string{"estuary", "buoy"},
		})
	}

	led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	ctxRes := hubAssembleTurnContext(hubTurnContextRequest{
		Session:    "sess-race-8way",
		EntryPoint: hubEntryPointMain,
		Query:      "Prepare afternoon maintenance rundown.",
		Pool:       pool,
		Visible:    hubVisible,
	}, led)
	if ctxRes.TurnGen != 1 {
		t.Fatalf("expected turnGen=1, got %d", ctxRes.TurnGen)
	}

	const workers = 8
	results := make([]hubRecallCallResult, workers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx] = led.RecallWithLedger(hubRecallRequest{
				Session:    "sess-race-8way",
				EntryPoint: hubEntryPointMain,
				Tag:        "estuary",
				Pool:       pool,
				Visible:    hubVisible,
				MaxBytes:   hubRecallMaxBytes,
			})
		}(w)
	}
	close(start)
	wg.Wait()

	seen := map[string]int{}
	totalReturned := 0
	for w, res := range results {
		if res.BudgetBytes != hubRecallMaxBytes {
			t.Fatalf("worker %d: budget=%d want %d", w, res.BudgetBytes, hubRecallMaxBytes)
		}
		if res.UsedBytes > hubRecallMaxBytes {
			t.Fatalf("worker %d: used=%d > %d", w, res.UsedBytes, hubRecallMaxBytes)
		}
		for _, h := range res.Hits {
			if prev, dup := seen[h.ID]; dup {
				t.Fatalf("concurrent duplicate ID %q returned by worker %d and worker %d", h.ID, prev, w)
			}
			seen[h.ID] = w
			totalReturned++
		}
	}
	if totalReturned != len(pool) {
		t.Fatalf("expected all %d entries partitioned across 8 concurrent calls without repeats, got %d", len(pool), totalReturned)
	}
}

// TestV08HubParity_TurnLedgerLRUEviction1024 verifies the 1,024-session in-process LRU cap.
func TestV08HubParity_TurnLedgerLRUEviction1024(t *testing.T) {
	led := newHubTurnRecallLedger(hubTurnLedgerMaxSessions)
	for i := 0; i < hubTurnLedgerMaxSessions; i++ {
		sess := fmt.Sprintf("sess-%04d", i)
		gen := led.BeginTurn(sess, false, false, []string{"item-1"}, nil)
		if gen != 1 {
			t.Fatalf("sess %s: gen=%d want 1", sess, gen)
		}
	}
	if got := led.SessionCount(); got != hubTurnLedgerMaxSessions {
		t.Fatalf("session count = %d, want %d", got, hubTurnLedgerMaxSessions)
	}

	// Touch sess-0000 so sess-0001 becomes the least recently used session.
	if gen := led.BeginTurn("sess-0000", false, false, []string{"item-1"}, nil); gen != 2 {
		t.Fatalf("sess-0000 gen=%d want 2", gen)
	}

	// Insert the 1,025th session -> must evict sess-0001 and keep count == 1,024.
	led.BeginTurn("sess-1024", false, false, []string{"item-1"}, nil)
	if got := led.SessionCount(); got != hubTurnLedgerMaxSessions {
		t.Fatalf("session count after LRU evict = %d, want %d", got, hubTurnLedgerMaxSessions)
	}
	if gen := led.SessionGen("sess-0001"); gen != 0 {
		t.Fatalf("expected LRU session sess-0001 to be evicted (gen=0), got gen=%d", gen)
	}
	if gen := led.SessionGen("sess-0000"); gen != 2 {
		t.Fatalf("expected recently touched sess-0000 to stay resident (gen=2), got gen=%d", gen)
	}
	if gen := led.SessionGen("sess-1024"); gen != 1 {
		t.Fatalf("expected newly added sess-1024 to be resident (gen=1), got gen=%d", gen)
	}
}

// TestV08HubParity_IntraCallSameTextDedup verifies that two distinct entry IDs sharing identical normalized text
// within the same single decisions_query call are deduplicated before spending budget (strictly 0 duplicates).
func TestV08HubParity_IntraCallSameTextDedup(t *testing.T) {
	pool := []memsrc.Entry{
		{ID: "dup-a", Text: "Calibrate estuary tide gauge every dawn", Status: "active", Rank: 880, Subjects: []string{"estuary"}},
		{ID: "dup-b", Text: "  Calibrate   estuary tide gauge every dawn ", Status: "active", Rank: 860, Subjects: []string{"estuary"}},
		{ID: "uniq-c", Text: "Record estuary water salinity at noon", Status: "active", Rank: 820, Subjects: []string{"estuary"}},
	}
	res := hubReplayTurnArmV8("sess-intracall", pool, hubVisible, nil, nil, "Morning workshop check.", []string{"estuary"}, "", nil, hubRecallMaxBytes)
	if res.DupCounts.Total != 0 {
		t.Fatalf("expected 0 within-turn duplicates, got %+v", res.DupCounts)
	}
	gotIDs := entryIDList(res.RecallHits)
	wantIDs := []string{"dup-a", "uniq-c"}
	if !slices.Equal(gotIDs, wantIDs) {
		t.Fatalf("intra-call dedup recall IDs = %v, want %v", gotIDs, wantIDs)
	}
}

// TestV08HubParity_EntryProjectMatchAndResolveRecallProject tests entry project matching and recall project resolution.
func TestV08HubParity_EntryProjectMatchAndResolveRecallProject(t *testing.T) {
	cases := []struct {
		name     string
		subjects []string
		slug     string
		projName string
		wantHas  bool
		wantHit  bool
	}{
		{"prefix_hit", []string{"scope:project:amber-kiln", "valve"}, "amber-kiln", "琥珀窑炉", true, true},
		{"prefix_other", []string{"scope:project:cobalt-pier", "valve"}, "amber-kiln", "琥珀窑炉", true, false},
		{"prefix_other_with_bare_mention_no_bleed", []string{"scope:project:cobalt-pier", "amber-kiln"}, "amber-kiln", "琥珀窑炉", true, false},
		{"bare_slug_hit", []string{"amber-kiln", "valve"}, "amber-kiln", "琥珀窑炉", false, true},
		{"bare_name_hit", []string{"琥珀窑炉", "valve"}, "amber-kiln", "琥珀窑炉", false, true},
		{"global_unscoped", []string{"scope:global", "valve"}, "amber-kiln", "琥珀窑炉", false, false},
		{"empty_prefix_ignored", []string{"scope:project:", "valve"}, "amber-kiln", "琥珀窑炉", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			has, hit := hubEntryProjectMatch(tc.subjects, tc.slug, tc.projName)
			if has != tc.wantHas || hit != tc.wantHit {
				t.Fatalf("hubEntryProjectMatch(%v, %q, %q) = (%v, %v), want (%v, %v)",
					tc.subjects, tc.slug, tc.projName, has, hit, tc.wantHas, tc.wantHit)
			}
		})
	}

	if s, n := hubResolveRecallProject(hubEntryPointMain, "", "amber-kiln", "琥珀窑炉"); s != "" || n != "" {
		t.Fatalf("main chat must not infer project, got (%q, %q)", s, n)
	}
	if s, n := hubResolveRecallProject(hubEntryPointLeader, "", "amber-kiln", "琥珀窑炉"); s != "amber-kiln" || n != "琥珀窑炉" {
		t.Fatalf("leader fallback = (%q, %q), want (amber-kiln, 琥珀窑炉)", s, n)
	}
	if s, n := hubResolveRecallProject(hubEntryPointLeader, "  Cobalt-Pier ", "amber-kiln", "琥珀窑炉"); s != "cobalt-pier" || n != "" {
		t.Fatalf("leader explicit override = (%q, %q), want (cobalt-pier, '')", s, n)
	}
}

// TestV08CarPreflightAndDeliveryReplayArmV8Synthetic verifies end-to-end Arm-0 vs Arm-V8 wiring
// in both `hardeval car-preflight -arm-v8` and `hardeval delivery-replay -arm-v8` using synthetic data.
func TestV08CarPreflightAndDeliveryReplayArmV8Synthetic(t *testing.T) {
	defer memsrc.ClearPagePoolCache()
	dir := t.TempDir()

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"t-proj-ok": {
				ID: "t-proj-ok", Facet: entry.Tools,
				Text:   "Calibrate amber-kiln pyrometer before firing ramp",
				Status: entry.Stable, Count: 4, First: "2026-11-18", Last: "2026-11-28",
				Tagged: true, Origin: entry.Behavior, Object: "amber-kiln",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "amber-kiln"}},
			},
			"t-other-proj": {
				ID: "t-other-proj", Facet: entry.Tools,
				Text:   "Cobalt pier pyrometer storage box key location",
				Status: entry.Stable, Count: 5, First: "2026-11-15", Last: "2026-11-28",
				Tagged: true, Origin: entry.Behavior, Object: "cobalt-pier",
				Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "cobalt-pier"}},
			},
			"w-ent": {
				ID: "w-ent", Facet: entry.World,
				Text:   "Kestrel-9 weather logger uploads pyrometer drift CSV",
				Status: entry.Stable, Count: 3, First: "2026-11-19", Last: "2026-11-28",
				Tagged: true, Origin: entry.Behavior, Object: "Kestrel-9",
			},
			"w-rec-1": {
				ID: "w-rec-1", Facet: entry.World,
				Text:   "Pyrometer thermocouple wire grade K tolerance table",
				Status: entry.Stable, Count: 3, First: "2026-11-19", Last: "2026-11-28",
				Tagged: true, Origin: entry.Behavior, Object: "thermocouple",
			},
		},
	}
	ls := &ledger.State{
		Version: ledger.StateVersion,
		Rules: map[string]*ledger.LedgerRule{
			"lr-stand": {
				ID: "lr-stand", Kind: ledger.KindRule, Status: ledger.StatusHard,
				Origin: ledger.OriginUserAuthored, Scope: "global",
				Text:     "Always verify pyrometer checksum before kiln ignition",
				Polarity: "check", HardReason: ledger.HardUserConfirmed,
				FirstSeen: "2026-11-10", LastEvidenceAt: "2026-11-28",
			},
		},
	}
	pt := &portrait.Portrait{
		Version:     portrait.CurrentVersion,
		DataThrough: "2026-11-28",
		BioOverview: strings.Repeat("Synthetic engineering overview text. ", 20),
	}

	writeJSON := func(name string, v any) string {
		p := filepath.Join(dir, name)
		b, err := json.MarshalIndent(v, "", "  ")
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
				"id":           "inc-v8-1",
				"day":          "2026-12-01",
				"prior_memory": true,
				"situation":    "Inspect Kestrel-9 pyrometer reading before firing amber-kiln.",
				"mistake":      "skipped pyrometer calibration",
				"want":         "calibrate pyrometer before ramp",
			},
		},
	})
	planPath := writeJSON("plan.json", map[string]any{
		"r0": map[string][]string{"inc-v8-1": {"pyrometer", "thermocouple"}},
	})
	projMapPath := writeJSON("project-map.json", map[string]string{
		"inc-v8-1": "amber-kiln",
	})
	attrPath := writeJSON("attr.json", map[string]any{
		"schema": "synth-attribution-v1",
		"cases": map[string]any{
			"inc-v8-1": map[string]any{
				"id":           "inc-v8-1",
				"day":          "2026-12-01",
				"delivered_r0": true,
				"target_ids":   []string{"t-proj-ok"},
			},
		},
	})
	targetsPath := writeJSON("targets.json", map[string][]string{
		"inc-v8-1": {"t-proj-ok"},
	})

	// 1. Run hardeval car-preflight -arm-v8.
	carOut := filepath.Join(dir, "car-out")
	if err := collabCarPreflight([]string{
		"-state", statePath,
		"-ledger", ledgerPath,
		"-portrait", portraitPath,
		"-cases", casesPath,
		"-tag-plan-r0", planPath,
		"-attribution", attrPath,
		"-project-map", projMapPath,
		"-promote-mode", "active",
		"-arm-v8",
		"-out", carOut,
	}); err != nil {
		t.Fatalf("collabCarPreflight -arm-v8: %v", err)
	}
	rawCar, err := os.ReadFile(filepath.Join(carOut, "preflight-report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var carRep carPreflightReport
	if err := json.Unmarshal(rawCar, &carRep); err != nil {
		t.Fatal(err)
	}
	if !carRep.ArmV8Enabled || carRep.ArmV8PerCallBudgetBytes != hubRecallMaxBytes {
		t.Fatalf("unexpected ArmV8 report header: %+v", carRep)
	}
	if len(carRep.Rounds) != 1 {
		t.Fatalf("expected 1 round, got %d", len(carRep.Rounds))
	}
	rm := carRep.Rounds[0]
	if rm.ArmV8WithinTurnDups == nil || rm.ArmV8WithinTurnDups.Total != 0 {
		t.Fatalf("Arm-V8 within-turn dups must be 0, got %+v", rm.ArmV8WithinTurnDups)
	}
	if rm.Arm0WithinTurnDups == nil || rm.Arm0WithinTurnDups.Total == 0 {
		t.Fatalf("expected Arm-0 baseline to exhibit >0 within-turn duplicates, got %+v", rm.Arm0WithinTurnDups)
	}
	if rm.ArmV8DeliveryMetrics == nil || rm.ArmV8DeliveryMetrics.EDR != 1.0 || rm.ArmV8DeliveryMetrics.EntityHits != 1 {
		t.Fatalf("unexpected Arm-V8 delivery metrics: %+v", rm.ArmV8DeliveryMetrics)
	}
	if _, ok := rm.ArmV8DeliveryMetrics.ByFacet["tools"]; !ok {
		t.Fatalf("expected by_facet[tools] in Arm-V8 delivery metrics, got %+v", rm.ArmV8DeliveryMetrics.ByFacet)
	}
	if rm.ArmV8VsArm0Delta == nil || rm.ArmV8VsArm0Delta.WithinTurnDupDropped != rm.Arm0WithinTurnDups.Total {
		t.Fatalf("unexpected Arm-V8 vs Arm-0 delta: %+v", rm.ArmV8VsArm0Delta)
	}
	// Verify other-project entry t-other-proj was excluded from Arm-V8 recall via the project map.
	rawV8Mem, err := os.ReadFile(filepath.Join(carOut, "armv8-r0-memories.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawV8Mem), "t-other-proj") {
		t.Fatalf("Arm-V8 failed project-map exclusion of other-project entry t-other-proj: %s", rawV8Mem)
	}

	// 2. Run hardeval delivery-replay -arm-v8.
	repOut := filepath.Join(dir, "replay-out")
	flatPlanPath := writeJSON("flat-plan.json", map[string][]string{
		"inc-v8-1": {"pyrometer", "thermocouple"},
	})
	if err := hardevalDeliveryReplay([]string{
		"-state", statePath,
		"-ledger", ledgerPath,
		"-portrait", portraitPath,
		"-cases", casesPath,
		"-tag-plan", flatPlanPath,
		"-targets", targetsPath,
		"-project-map", projMapPath,
		"-budgets", "16384",
		"-promote-mode", "active",
		"-arm-v8",
		"-out", repOut,
		"-label", "v8-synth",
	}); err != nil {
		t.Fatalf("hardevalDeliveryReplay -arm-v8: %v", err)
	}
	rawRep, err := os.ReadFile(filepath.Join(repOut, "delivery-replay-v8-synth.json"))
	if err != nil {
		t.Fatal(err)
	}
	var dr deliveryReplayReport
	if err := json.Unmarshal(rawRep, &dr); err != nil {
		t.Fatal(err)
	}
	if dr.ArmMode != "arm-v8" {
		t.Fatalf("delivery-replay arm_mode=%q want arm-v8", dr.ArmMode)
	}
	bs := dr.ByBudget["16384"]
	if bs.PerCallBudgetBytes != hubRecallMaxBytes {
		t.Fatalf("per_call_budget_bytes=%d want %d", bs.PerCallBudgetBytes, hubRecallMaxBytes)
	}
	if bs.WithinTurnDups == nil || bs.WithinTurnDups.Total != 0 {
		t.Fatalf("delivery-replay Arm-V8 within_turn_dups=%+v want 0", bs.WithinTurnDups)
	}
	if bs.Arm0WithinTurnDups == nil || bs.Arm0WithinTurnDups.Total == 0 {
		t.Fatalf("delivery-replay expected Arm-0 baseline dup > 0, got %+v", bs.Arm0WithinTurnDups)
	}
	if bs.DeliveryMetrics == nil || bs.DeliveryMetrics.EDR != 1.0 || bs.DeliveryMetrics.EntityHits != 1 {
		t.Fatalf("delivery-replay delivery_metrics=%+v", bs.DeliveryMetrics)
	}
	if len(bs.Cases) != 1 || !bs.Cases[0].DeliveredInEntity || !slices.Contains(bs.Cases[0].DeliveredIDs, "t-proj-ok") {
		t.Fatalf("delivery-replay case did not record entity delivery for t-proj-ok: %+v", bs.Cases)
	}
}

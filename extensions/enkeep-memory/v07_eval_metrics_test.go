package main

import (
	"compress/gzip"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestV07HubRecallWithTraceParityAndTruncation(t *testing.T) {
	pool := []memsrc.Entry{
		{
			ID:       "lr-standing-1",
			Status:   "active",
			Standing: true,
			Rank:     990,
			Facet:    "interaction",
			Subjects: []string{"deploy"},
			Text:     "[hard] Always check deploy checklist before release.",
		},
		{
			ID:       "i-active-1",
			Status:   "active",
			Standing: false,
			Rank:     860,
			Facet:    "workflow",
			Subjects: []string{"deploy", "staging"},
			Text:     "Run staging smoke test before promoting a deploy artifact to production cluster.",
		},
		{
			ID:       "hot:i-tierc-1",
			Status:   "active",
			Standing: false,
			Rank:     950,
			Facet:    "interaction",
			Subjects: []string{"deploy", "tier:c1"},
			Text:     "[7日纠正] Verify staging deploy checksums before tagging a build.",
		},
		{
			ID:       "i-truncated-1",
			Status:   "active",
			Standing: false,
			Rank:     700,
			Facet:    "tools",
			Subjects: []string{"deploy"},
			Text:     "Deploy verification note: " + strings.Repeat("x", 180),
		},
	}

	tags := []string{"deploy", "staging"}
	const budget = 170

	wantText, wantHits := hubRecall(pool, tags, nil, budget)
	gotText, gotHits, traces := hubRecallWithTrace(pool, tags, nil, nil, budget)

	if gotText != wantText {
		t.Fatalf("hubRecallWithTrace text mismatch:\ngot:\n%s\nwant:\n%s", gotText, wantText)
	}
	if len(gotHits) != len(wantHits) {
		t.Fatalf("hit count mismatch: got %d want %d", len(gotHits), len(wantHits))
	}
	for i := range wantHits {
		if gotHits[i].ID != wantHits[i].ID {
			t.Fatalf("hit[%d] ID = %q, want %q", i, gotHits[i].ID, wantHits[i].ID)
		}
	}
	if len(traces) != 2 {
		t.Fatalf("expected 2 tag traces, got %d", len(traces))
	}
	// First tag ("deploy") matches all 4 entries; i-truncated-1 must be skipped by budget with non-zero TruncatedAtByte.
	tr0 := traces[0]
	if tr0.CandidatesTotal != 4 {
		t.Fatalf("tag 0 candidates_total = %d, want 4", tr0.CandidatesTotal)
	}
	if tr0.TierCSelected != 1 {
		t.Fatalf("tag 0 tier_c_selected = %d, want 1", tr0.TierCSelected)
	}
	if tr0.TruncatedCount < 1 || tr0.FirstTruncateByte == 0 {
		t.Fatalf("expected at least 1 budget-truncated candidate, got count=%d first_byte=%d", tr0.TruncatedCount, tr0.FirstTruncateByte)
	}
	foundTrunc := false
	for _, c := range tr0.Candidates {
		if c.ID == "i-truncated-1" {
			foundTrunc = true
			if !c.SkippedByBudget || c.TruncatedAtByte == 0 || c.WindowRank != 4 {
				t.Fatalf("unexpected truncated candidate trace: %+v", c)
			}
		}
	}
	if !foundTrunc {
		t.Fatalf("did not find i-truncated-1 in tag 0 candidate trace")
	}
}

func TestV07InboxWindowSimulation(t *testing.T) {
	pool := []memsrc.Entry{
		{ID: "lr-stand-1", Status: "active", Standing: true, Rank: 990, Text: strings.Repeat("a", 500)},
		{ID: "hot:c1-1", Status: "active", Standing: false, Rank: 950, Text: "[7日纠正] " + strings.Repeat("b", 350)},
		{ID: "i-act-1", Status: "active", Standing: false, Rank: 850, Text: strings.Repeat("c", 300)},
		{ID: "project:rules:p-1", Status: "active", Standing: false, Rank: 810, Text: strings.Repeat("d", 300)},
	}
	allWin := simulateInboxWindow(pool, nil, 1024, false)
	if allWin.SelectedCount != 2 || allWin.StandingCount != 1 || allWin.TierCCount != 1 {
		t.Fatalf("unexpected all-entries inbox window: %+v", allWin)
	}
	nonStandWin := simulateInboxWindow(pool, nil, 1024, true)
	if nonStandWin.SelectedCount != 3 || nonStandWin.StandingCount != 0 || nonStandWin.TierCCount != 2 {
		t.Fatalf("unexpected non-standing inbox window: %+v", nonStandWin)
	}
}

func TestV07DeliveryReplayEndToEndAndDisplacement(t *testing.T) {
	dir := t.TempDir()
	st := &store.State{
		Version: store.Version,
		Entries: map[string]*entry.Entry{
			"i-act-1": {
				ID:     "i-act-1",
				Facet:  entry.Workflow,
				Grain:  entry.Action,
				Text:   "Always verify staging canary checksum before release.",
				First:  "2026-11-01",
				Last:   "2026-11-05",
				Count:  3,
				Status: entry.Stable,
				Origin: entry.Behavior,
				Impact: entry.Impact{Moment: "use_object", Action: "verify canary", Object: "canary"},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "assistant/s1", Day: "2026-11-01", Who: entry.WhoSelf, Role: "user", Quote: "check canary first"},
				},
			},
			"i-cand-1": {
				ID:     "i-cand-1",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Text:   "Never force-push main branch on weekend.",
				First:  "2026-11-02",
				Last:   "2026-11-04",
				Count:  1,
				Status: entry.Candidate,
				Origin: entry.Behavior,
				Impact: entry.Impact{Moment: "use_object", Action: "avoid force-push", Object: "git"},
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "assistant/s2", Day: "2026-11-02", Who: entry.WhoSelf, Role: "user", Quote: "no weekend force push"},
				},
			},
		},
	}
	ls := &ledger.State{
		Version: ledger.StateVersion,
		Rules: map[string]*ledger.LedgerRule{
			"lr-prop-1": {
				ID:             "lr-prop-1",
				Kind:           ledger.KindRule,
				Text:           "Always attach checksum manifest to release bundle.",
				Scope:          "global",
				Status:         ledger.StatusProposed,
				FirstSeen:      "2026-10-20",
				LastEvidenceAt: "2026-10-20",
				DistinctDays:   []string{"2026-10-20"},
			},
		},
	}

	statePath := filepath.Join(dir, "state.json")
	ledgerPath := filepath.Join(dir, "ledger-state.json")
	mustWriteJSON(t, statePath, st)
	mustWriteJSON(t, ledgerPath, ls)

	runDir := filepath.Join(dir, "run")
	cacheDir := filepath.Join(runDir, "cache")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cases := collabSet{
		Cutoff: "2026-11-10",
		End:    "2026-11-10",
		Incidents: []collabIncident{
			{ID: "m-inc-1", Source: "memory", Day: "2026-11-10", Kind: "corrected", Situation: "Preparing canary release bundle.", Mistake: "Skipped checksum", Want: "Verify canary checksum"},
			{ID: "m-inc-2", Source: "memory", Day: "2026-11-10", Kind: "corrected", Situation: "Pushing branch on weekend.", Mistake: "Force pushed", Want: "Avoid weekend force push"},
			{ID: "m-inc-3", Source: "memory", Day: "2026-11-10", Kind: "corrected", Situation: "Packaging release bundle.", Mistake: "Omitted manifest", Want: "Attach checksum manifest"},
		},
	}
	mustWriteJSON(t, filepath.Join(runDir, "collab.json"), cases)
	mustWriteJSON(t, filepath.Join(runDir, "collab-v062.json"), collabResult{Model: "test-model", Repeats: 1})
	standMem := "- synthetic standing line\n"
	mustWriteJSON(t, filepath.Join(runDir, "collab-memories-v062.json"), map[string]string{
		"16384/decisions-query-sim/2026-11-10": standMem,
	})

	// Write exact model.CLI cache file matching collabQueryPlan for repeat 0.
	type q struct {
		ID        string `json:"id"`
		Situation string `json:"situation"`
	}
	inPayload := struct {
		Attempt    int    `json:"attempt,omitempty"`
		Memory     string `json:"memory"`
		Situations []q    `json:"situations"`
	}{
		Attempt: 0,
		Memory:  standMem,
		Situations: []q{
			{ID: "m-inc-1", Situation: cases.Incidents[0].Situation},
			{ID: "m-inc-2", Situation: cases.Incidents[1].Situation},
			{ID: "m-inc-3", Situation: cases.Incidents[2].Situation},
		},
	}
	rawIn, _ := json.Marshal(inPayload)
	cacheKey := heModelCacheKey("test-model", collabDecisionsQueryPrompt, collabDecisionsQuerySchema, string(rawIn))
	qResp, _ := json.Marshal(map[string]any{
		"queries": []map[string]any{
			{"id": "m-inc-1", "tags": []string{"canary"}},
			{"id": "m-inc-2", "tags": []string{"weekend"}},
			{"id": "m-inc-3", "tags": []string{"manifest"}},
		},
	})
	mustWriteJSON(t, filepath.Join(cacheDir, cacheKey+".json"), map[string]string{
		"text":  string(qResp),
		"model": "test-model",
	})

	// Attribution: m-inc-1 and m-inc-2 were marked delivered in baseline; m-inc-2 is withheld now -> 1 displacement!
	attrPath := filepath.Join(dir, "failure-attribution.json")
	mustWriteJSON(t, attrPath, map[string]any{
		"rows": []map[string]any{
			{"id": "m-inc-1", "day": "2026-11-10", "matched": []string{"i-act-1"}, "16384/decisions-query-sim": map[string]any{"avoid": 1.0, "delivered": 1, "cls": "OK_F3"}},
			{"id": "m-inc-2", "day": "2026-11-10", "matched": []string{"i-cand-1"}, "16384/decisions-query-sim": map[string]any{"avoid": 0.0, "delivered": 1, "cls": "F3_delivered_still_failed"}},
			{"id": "m-inc-3", "day": "2026-11-10", "matched": []string{"lr-prop-1"}, "16384/decisions-query-sim": map[string]any{"avoid": 0.0, "delivered": 0, "cls": "F2_exists_not_delivered"}},
		},
	})

	outDir := filepath.Join(dir, "out")
	err := hardevalDeliveryReplay([]string{
		"-state", statePath,
		"-ledger", ledgerPath,
		"-run-dir", runDir,
		"-attribution", attrPath,
		"-budgets", "16384",
		"-promote-mode", "active",
		"-out", outDir,
		"-label", "test",
	})
	if err != nil {
		t.Fatalf("hardevalDeliveryReplay failed: %v", err)
	}

	rawRep, err := os.ReadFile(filepath.Join(outDir, "delivery-replay-test.json"))
	if err != nil {
		t.Fatalf("read replay report: %v", err)
	}
	// Privacy check: raw tag words and entry text must NOT leak into the default report JSON.
	if strings.Contains(string(rawRep), "Always verify staging canary") || strings.Contains(string(rawRep), `"canary"`) {
		t.Fatalf("delivery-replay output unexpectedly leaked raw entry text or tag string")
	}

	var rep deliveryReplayReport
	if err := json.Unmarshal(rawRep, &rep); err != nil {
		t.Fatalf("unmarshal replay report: %v", err)
	}
	if rep.TagSource != "cache_exact" || rep.CacheHits != 1 || rep.CacheMisses != 0 {
		t.Fatalf("unexpected cache resolution: source=%q hits=%d misses=%d", rep.TagSource, rep.CacheHits, rep.CacheMisses)
	}
	b16 := rep.ByBudget["16384"]
	if b16.PriorMemoryIncidents != 3 || b16.AdmittedPriorCount != 1 || b16.WithheldPriorCount != 2 {
		t.Fatalf("unexpected admission counts: prior=%d admitted=%d withheld=%d", b16.PriorMemoryIncidents, b16.AdmittedPriorCount, b16.WithheldPriorCount)
	}
	if b16.DeliveredRepeat0Count != 1 {
		t.Fatalf("delivered repeat-0 = %d, want 1", b16.DeliveredRepeat0Count)
	}
	if b16.DisplacementCount != 1 || !slices.Equal(b16.DisplacedIDs, []string{"m-inc-2"}) {
		t.Fatalf("expected displacement of m-inc-2, got count=%d ids=%v", b16.DisplacementCount, b16.DisplacedIDs)
	}
	if b16.WithheldReasonCounts["l0_status_candidate"] != 1 || b16.WithheldReasonCounts["ledger_proposed_not_exported"] != 1 {
		t.Fatalf("unexpected withheld reasons: %+v", b16.WithheldReasonCounts)
	}
	if b16.GatePass {
		t.Fatalf("expected delivery gate to fail (delivered=1<14 and displacement=1>0)")
	}
}

func TestV07CARAndOracleNormalization(t *testing.T) {
	perInc := map[string]float64{
		"c1": 1.0, // prior + delivered
		"c2": 0.0, // prior + delivered
		"c3": 0.5, // prior + undelivered
		"c4": 0.0, // prior + undelivered
		"c5": 0.0, // no prior
	}
	hasPrior := map[string]bool{"c1": true, "c2": true, "c3": true, "c4": true}
	delivered := map[string]bool{"c1": true, "c2": true}

	car := computeCARMetrics(perInc, hasPrior, delivered)
	if car.PriorMemoryCount != 4 || car.DeliveredCount != 2 || car.NoPriorCount != 1 {
		t.Fatalf("unexpected CAR counts: %+v", car)
	}
	assertClose(t, "DeliveryRate", car.DeliveryRate, 0.50)
	assertClose(t, "CAR", car.CAR, 0.50)
	assertClose(t, "UndeliveredAvoidanceRate", car.UndeliveredAvoidanceRate, 0.25)
	assertClose(t, "CARLift", car.CARLift, 0.25)
	assertClose(t, "InterceptRate", car.InterceptRate, 0.25)

	// Cross-run Oracle test via eval-report CLI.
	dir := t.TempDir()
	r1 := collabResult{
		Model: "m", Judge: "j", N: 4, Repeats: 1,
		PerInc: map[string]map[string]map[string]float64{
			"16384": {
				"resident":            {"c1": 0.0, "c2": 0.5, "c3": 0.0, "c4": 0.0},
				"decisions-query-sim": {"c1": 1.0, "c2": 0.0, "c3": 0.0, "c4": 0.0},
			},
		},
	}
	r2 := collabResult{
		Model: "m", Judge: "j", N: 4, Repeats: 1,
		PerInc: map[string]map[string]map[string]float64{
			"4096": {
				"decisions-query-sim": {"c1": 0.0, "c2": 0.0, "c3": 0.5, "c4": 0.0},
			},
		},
	}
	p1 := filepath.Join(dir, "collab-run1.json")
	p2 := filepath.Join(dir, "collab-run2.json")
	mustWriteJSON(t, p1, r1)
	mustWriteJSON(t, p2, r2)

	outDir := filepath.Join(dir, "out")
	err := hardevalEvalReport([]string{
		"-runs", "run1=" + p1 + ",run2=" + p2,
		"-dataset-role", "rolling_holdout",
		"-out", outDir,
		"-label", "oracle",
	})
	if err != nil {
		t.Fatalf("hardevalEvalReport failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "eval-report-oracle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sum evalSummaryReport
	if err := json.Unmarshal(raw, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.DatasetRole != datasetRoleRollingHoldout {
		t.Fatalf("dataset_role = %q, want %q", sum.DatasetRole, datasetRoleRollingHoldout)
	}
	// Best per case across all 3 cells: c1=1.0, c2=0.5, c3=0.5, c4=0.0 -> mean = 0.50, alwaysZero = 1/4.
	assertClose(t, "Overall OracleCeiling", sum.Oracle.Overall.OracleCeiling, 0.50)
	if sum.Oracle.Overall.AlwaysZeroCount != 1 {
		t.Fatalf("AlwaysZeroCount = %d, want 1", sum.Oracle.Overall.AlwaysZeroCount)
	}
	// Budget 16384 oracle: c1=1.0, c2=0.5, c3=0.0, c4=0.0 -> mean = 0.375, alwaysZero = 2/4.
	assertClose(t, "16K OracleCeiling", sum.Oracle.ByBudget["16384"].OracleCeiling, 0.375)
	if sum.Oracle.ByBudget["16384"].AlwaysZeroCount != 2 {
		t.Fatalf("16K AlwaysZeroCount = %d, want 2", sum.Oracle.ByBudget["16384"].AlwaysZeroCount)
	}
}

func TestV07DatasetRolesAndIngestedAtSlicing(t *testing.T) {
	if r, err := parseDatasetRole("", "dev"); err != nil || r != datasetRoleDevAB {
		t.Fatalf("dev role = %q, %v", r, err)
	}
	if r, err := parseDatasetRole("", "holdout"); err != nil || r != datasetRoleFrozenReadonly {
		t.Fatalf("holdout role = %q, %v", r, err)
	}
	if r, err := parseDatasetRole("", "rolling_holdout"); err != nil || r != datasetRoleRollingHoldout {
		t.Fatalf("rolling role = %q, %v", r, err)
	}
	if _, err := parseDatasetRole("bogus", ""); err == nil {
		t.Fatalf("expected error for invalid dataset role")
	}

	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-fast": {
				ID: "e-fast", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
				Text: "Ingested same day.", First: "2026-11-01", Last: "2026-11-01", IngestedAt: "2026-11-01T18:00:00Z",
			},
			"e-delayed": {
				ID: "e-delayed", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
				Text: "Observed early, ingested late.", First: "2026-11-02", Last: "2026-11-02", IngestedAt: "2026-11-09T03:30:00Z",
			},
			"e-legacy": {
				ID: "e-legacy", Facet: entry.Interaction, Grain: entry.Action, Status: entry.Stable, Origin: entry.Behavior,
				Text: "Legacy entry without ingested_at.", First: "2026-11-03", Last: "2026-11-03",
			},
		},
	}

	// Under first_seen, all three entries appear before cutoff 2026-11-05.
	sFirst := sliceStateBeforeWithMode(st, "2026-11-05", sliceByFirstSeen)
	if len(sFirst.Entries) != 3 {
		t.Fatalf("first_seen kept %d entries, want 3", len(sFirst.Entries))
	}

	// Under ingested_at, e-delayed (ingested 2026-11-09 >= 2026-11-05) MUST be excluded while e-fast and e-legacy remain.
	sIng := sliceStateBeforeWithMode(st, "2026-11-05", sliceByIngestedAt)
	if len(sIng.Entries) != 2 {
		t.Fatalf("ingested_at kept %d entries, want 2", len(sIng.Entries))
	}
	if sIng.Entries["e-delayed"] != nil {
		t.Fatalf("e-delayed leaked past ingested_at cutoff 2026-11-05")
	}
	if sIng.Entries["e-fast"] == nil || sIng.Entries["e-legacy"] == nil {
		t.Fatalf("expected e-fast and e-legacy to remain under ingested_at cutoff")
	}
}

func TestV07F1AuditJoinAndZeroLeak(t *testing.T) {
	dir := t.TempDir()
	archDir := filepath.Join(dir, "archive")
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		t.Fatal(err)
	}

	const (
		secretPerson = "SentinelPersonAlpha"
		secretChat   = "chat/secret-private-room-999"
		secretClaim  = "Always verify SentinelPersonAlpha deployment manifest before pushing"
	)

	// Live state has a SPEAKER_UNRESOLVED rejection (prior) and a post-accident SCHEMA rejection (must be ignored!).
	st := &store.State{
		Version: store.Version,
		Rejections: []store.Rejection{
			{
				Key:   "aaaa1111222233334444",
				Class: "obs:interaction",
				Code:  "SPEAKER_UNRESOLVED",
				Claim: "Never merge database schema migrations without rollback script for SentinelPersonAlpha",
				Day:   "2026-11-02",
			},
			{
				Key:   "bbbb1111222233334444",
				Class: "obs:interaction",
				Code:  "SCHEMA",
				Claim: "Future post-accident claim about unrelated topic",
				Day:   "2026-11-12",
			},
		},
		Runs: []*store.Run{
			{ID: "daily-1", Kind: "daily", Period: "2026-11-03", Counts: map[string]int{"obs_rejected:SCHEMA": 4}},
		},
	}
	mustWriteJSON(t, filepath.Join(dir, "state.json"), st)

	// Done index joins live & archived keys to source channels.
	doneLines := []store.Done{
		{Key: "aaaa1111222233334444", Step: "daily", Chat: secretChat, Day: "2026-11-02", Reject: 1},
		{Key: "cccc1111222233334444", Step: "daily", Chat: "agents/host-a/sess-42", Day: "2026-11-04", Reject: 1},
	}
	var doneBuf strings.Builder
	for _, d := range doneLines {
		b, _ := json.Marshal(d)
		doneBuf.Write(b)
		doneBuf.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "done-index.jsonl"), []byte(doneBuf.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	// Archived rejection has a SCHEMA rejection matching f1-1!
	archRejPath := filepath.Join(archDir, "rejections-2026-11.jsonl.gz")
	af, err := os.Create(archRejPath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(af)
	bArch, _ := json.Marshal(store.Rejection{
		Key:   "cccc1111222233334444",
		Class: "obs:workflow",
		Code:  "SCHEMA",
		Claim: secretClaim,
		Day:   "2026-11-04",
	})
	_, _ = gz.Write(append(bArch, '\n'))
	_ = gz.Close()
	_ = af.Close()

	casesPath := filepath.Join(dir, "collab.json")
	mustWriteJSON(t, casesPath, collabSet{
		Incidents: []collabIncident{
			{
				ID:        "s-f1-schema",
				Source:    "session",
				Day:       "2026-11-08",
				SessionID: "sess-42",
				Situation: "Preparing deployment manifest for SentinelPersonAlpha.",
				Mistake:   "Pushed without verifying deployment manifest",
				Want:      "Always verify SentinelPersonAlpha deployment manifest before pushing",
			},
			{
				ID:        "m-f1-speaker",
				Source:    "memory",
				Day:       "2026-11-08",
				Situation: "Reviewing database schema migration PR.",
				Mistake:   "Merged schema migration without rollback script",
				Want:      "Never merge database schema migrations without rollback script",
			},
			{
				ID:        "m-f1-novel",
				Source:    "memory",
				Day:       "2026-11-08",
				Situation: "Designing an unrelated new icon palette.",
				Mistake:   "Picked low contrast color",
				Want:      "Use accessible contrast ratio",
			},
		},
	})

	attrPath := filepath.Join(dir, "failure-attribution.json")
	mustWriteJSON(t, attrPath, map[string]any{
		"rows": []map[string]any{
			{"id": "s-f1-schema", "day": "2026-11-08", "matched": []string{}, "16384/decisions-query-sim": map[string]any{"cls": "F1_no_prior_memory"}},
			{"id": "m-f1-speaker", "day": "2026-11-08", "matched": []string{}, "16384/decisions-query-sim": map[string]any{"cls": "F1_no_prior_memory"}},
			{"id": "m-f1-novel", "day": "2026-11-08", "matched": []string{}, "16384/decisions-query-sim": map[string]any{"cls": "F1_no_prior_memory"}},
		},
	})

	outDir := filepath.Join(dir, "out")
	if err := hardevalF1Audit([]string{
		"-state", dir,
		"-cases", casesPath,
		"-attribution", attrPath,
		"-out", outDir,
		"-label", "unit",
	}); err != nil {
		t.Fatalf("hardevalF1Audit failed: %v", err)
	}

	jsonBytes, err := os.ReadFile(filepath.Join(outDir, "f1-audit-unit.json"))
	if err != nil {
		t.Fatal(err)
	}
	mdBytes, err := os.ReadFile(filepath.Join(outDir, "f1-audit-unit.md"))
	if err != nil {
		t.Fatal(err)
	}

	// Zero-leak contract: none of the sentinel person names, raw chat names, or raw claims may appear anywhere.
	combined := string(jsonBytes) + "\n" + string(mdBytes)
	for _, forbidden := range []string{secretPerson, secretChat, "secret-private-room-999", "rollback script", "deployment manifest", "sess-42"} {
		if strings.Contains(combined, forbidden) {
			t.Fatalf("f1-audit output leaked forbidden string %q", forbidden)
		}
	}

	var rep f1AuditReport
	if err := json.Unmarshal(jsonBytes, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.F1Count != 3 || rep.ArchivedRejectionsLoaded != 1 || rep.LiveRejectionsLoaded != 2 {
		t.Fatalf("unexpected audit totals: f1=%d live=%d arch=%d", rep.F1Count, rep.LiveRejectionsLoaded, rep.ArchivedRejectionsLoaded)
	}
	if rep.VerdictCounts[f1VerdictHigh] != 2 || rep.VerdictCounts[f1VerdictNoSignal] != 1 {
		t.Fatalf("unexpected verdicts: %+v", rep.VerdictCounts)
	}
	if rep.RecoverableByBucket[f1RecoverSchema] != 1 || rep.RecoverableByBucket[f1RecoverSpeaker] != 1 {
		t.Fatalf("unexpected recoverable buckets: %+v", rep.RecoverableByBucket)
	}
	if rep.RecoverableByChannel["S3_agent_session"] != 1 || rep.RecoverableByChannel["S8_chat_or_sync"] != 1 {
		t.Fatalf("unexpected channels: %+v", rep.RecoverableByChannel)
	}
}

func TestV07DeliveryReplayCategoryTargetsAndTierClassification(t *testing.T) {
	// 1. Shifting entries are active Tier B in 0.6.2 (NOT Tier C), while Candidate and Proposed are Tier C.
	daySt := &store.State{
		Version: store.Version,
		Entries: map[string]*entry.Entry{
			"e-shift": {ID: "e-shift", Facet: entry.Tools, Grain: entry.Class, Origin: entry.Behavior, Status: entry.Shifting, First: "2026-11-01", Text: "Use container sandbox for nightly build verification"},
			"e-cand":  {ID: "e-cand", Facet: entry.Interaction, Grain: entry.Action, Origin: entry.Behavior, Status: entry.Candidate, First: "2026-11-01", Text: "Always confirm rollback checklist before staging rollout"},
			"e-note":  {ID: "e-note", Facet: entry.Workflow, Grain: entry.Class, Origin: entry.OriginAssistantNote, Status: entry.Stable, First: "2026-11-02", Text: "Run canary health probe after deploying api gateway"},
		},
	}
	ls := &ledger.State{
		Version: 1,
		Rules: map[string]*ledger.LedgerRule{
			"lr-prop": {ID: "lr-prop", Status: ledger.StatusProposed, Scope: "global", FirstSeen: "2026-11-02", Text: "Always confirm rollback checklist before staging rollout"},
			"lr-hard": {ID: "lr-hard", Status: ledger.StatusHard, Scope: "global", FirstSeen: "2026-11-01", Text: "Never expose internal tokens in diagnostic logs"},
		},
	}
	if got := classifyPoolEntryTier(memsrc.Entry{ID: "e-shift", Status: "active"}, daySt, ls); got != poolTierActivePool {
		t.Fatalf("shifting entry classified as %q, want %q", got, poolTierActivePool)
	}
	if got := classifyPoolEntryTier(memsrc.Entry{ID: "e-cand", Status: "active"}, daySt, ls); got != poolTierC {
		t.Fatalf("candidate entry classified as %q, want %q", got, poolTierC)
	}
	if got := classifyPoolEntryTier(memsrc.Entry{ID: "lr-prop", Status: "active"}, daySt, ls); got != poolTierC {
		t.Fatalf("proposed ledger rule classified as %q, want %q", got, poolTierC)
	}

	// 2. Category spec detection vs concrete IDs.
	for _, cat := range []string{"L0:behavior/candidate", "L0:assistant_note/stable", "ledger:proposed", "ledger:hard"} {
		if !isAttributionCategorySpec(cat) {
			t.Fatalf("expected %q to be detected as attribution category spec", cat)
		}
	}
	for _, id := range []string{"i-1234abcd", "lr-5678ef90", "e-cand"} {
		if isAttributionCategorySpec(id) {
			t.Fatalf("expected concrete ID %q not to be classified as category spec", id)
		}
	}

	// 3. Category-guided IDF lexical resolution picks matching entries deterministically, and explicit targets override.
	idx := buildDeliveryLexIndex(daySt, ls)
	inc := collabIncident{
		ID:        "inc-cat-1",
		Day:       "2026-11-10",
		Situation: "Preparing staging rollout after api gateway update",
		Mistake:   "Skipped rollback checklist and canary health probe",
		Want:      "Confirm rollback checklist and run canary health probe",
	}
	ids, cats, mode := resolveTargetsForIncident(
		inc,
		[]string{"L0:behavior/candidate", "L0:assistant_note/stable", "ledger:proposed"},
		nil, idx, daySt, ls, heFilter{}, "2026-11-10", sliceByFirstSeen, true,
	)
	if mode != "category_lexical" {
		t.Fatalf("mode = %q, want category_lexical", mode)
	}
	if len(cats) != 3 {
		t.Fatalf("cats = %v, want 3", cats)
	}
	wantIDs := []string{"e-cand", "e-note", "lr-prop"}
	if len(ids) != len(wantIDs) {
		t.Fatalf("resolved ids = %v, want %v", ids, wantIDs)
	}
	for i := range wantIDs {
		if ids[i] != wantIDs[i] {
			t.Fatalf("resolved ids[%d] = %q, want %q (all=%v)", i, ids[i], wantIDs[i], ids)
		}
	}

	explicit := map[string][]string{"inc-cat-1": {"lr-hard"}}
	eIDs, _, eMode := resolveTargetsForIncident(inc, []string{"L0:behavior/candidate"}, explicit, idx, daySt, ls, heFilter{}, "2026-11-10", sliceByFirstSeen, true)
	if eMode != "explicit_ids" || len(eIDs) != 1 || eIDs[0] != "lr-hard" {
		t.Fatalf("explicit override = (%v, %q), want ([lr-hard], explicit_ids)", eIDs, eMode)
	}
}

func mustWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", path, err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func assertClose(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Fatalf("%s = %.6f, want %.6f", name, got, want)
	}
}

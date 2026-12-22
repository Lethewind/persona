package main

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

// buildSyntheticX0Fixtures creates a purely synthetic English store/ledger/portrait/overview fixture
// exercising sensitive L0, space-scoped L0, Band 0 7-day TTL boundary, sensitive portrait dims,
// Focus people dual-channel exports, and externalized quotes-v3.jsonl resolution.
func buildSyntheticX0Fixtures(t *testing.T) (statePath string, st *store.State, ls *ledger.State, pt *portrait.Portrait, ov *overview.State) {
	t.Helper()
	dir := t.TempDir()

	quoteA := "Always verify database migrations on staging before promoting to production."
	quoteB := "Keep batches small and label each weekly jam lid by fruit."
	quoteHot := "Never skip canary checks after schema changes."
	quotePerson := "Kappa Lumen coordinates the platform release calendar."
	refA := entry.QuoteRefFor(quoteA)
	refB := entry.QuoteRefFor(quoteB)
	refHot := entry.QuoteRefFor(quoteHot)
	refPerson := entry.QuoteRefFor(quotePerson)

	qs := store.NewQuoteSidecar(filepath.Join(dir, store.QuotesSidecarFile))
	if _, err := qs.AppendBatch(map[string]string{
		refA:      quoteA,
		refB:      quoteB,
		refHot:    quoteHot,
		refPerson: quotePerson,
	}); err != nil {
		t.Fatalf("append synthetic quotes: %v", err)
	}

	st = &store.State{
		Version: store.Version,
		Switches: map[string]entry.SwitchSetting{
			entry.K14People:   {Value: "on"},
			entry.K15Inferred: {Value: "on"},
		},
		ActiveDays: []string{"2026-06-01", "2026-06-03", "2026-06-05", "2026-06-08", "2026-06-11"},
		Contacts: map[string]*entry.Contact{
			"person:kappa_lumen": {
				Person:       "person:kappa_lumen",
				Name:         "Kappa Lumen",
				Score:        100,
				PortraitTier: entry.PortraitTierFocus,
				Ties:         map[string]int{"dm": 5},
				First:        "2026-06-01",
				Last:         "2026-06-08",
			},
		},
		Entries: map[string]*entry.Entry{
			"w-syn-deploy-01": {
				ID:        "w-syn-deploy-01",
				Facet:     entry.Workflow,
				Type:      "workflow_policy",
				Status:    entry.Stable,
				First:     "2026-06-01",
				Last:      "2026-06-08",
				Text:      "Verify database migrations on staging before promoting to production.",
				Situation: "staging database migration release",
				Object:    "staging",
				Count:     2,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/c1", Day: "2026-06-01", Who: entry.WhoSelf, Authority: entry.AuthDirectSelfCorrection, QuoteRef: refA},
					{Source: entry.SrcAssistant, Ref: "chats/c2", Day: "2026-06-05", Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement, QuoteRef: refA},
				},
			},
			"i-syn-brief-02": {
				ID:        "i-syn-brief-02",
				Facet:     entry.Interaction,
				Type:      "reporting_style",
				Status:    entry.Stable,
				First:     "2026-06-02",
				Last:      "2026-06-07",
				Text:      "Keep batches small and label each weekly jam lid by fruit.",
				Situation: "weekly jam batch labelling",
				Count:     2,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/c3", Day: "2026-06-02", Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement, QuoteRef: refB},
					{Source: entry.SrcAssistant, Ref: "chats/c4", Day: "2026-06-07", Who: entry.WhoSelf, Authority: entry.AuthDirectSelfStatement, QuoteRef: refB},
				},
			},
			"p-syn-health-03": {
				ID:         "p-syn-health-03",
				Facet:      entry.Persona,
				Type:       "personal_note",
				Status:     entry.Stable,
				First:      "2026-06-03",
				Last:       "2026-06-06",
				Text:       "Prefers watering ferns after late afternoon staging checkups.",
				Object:     "staging",
				Categories: []entry.Category{{Name: "health", By: "user"}},
				Count:      1,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/c5", Day: "2026-06-03", Who: entry.WhoSelf, QuoteRef: refB},
				},
			},
			"p-syn-space-04": {
				ID:          "p-syn-space-04",
				Facet:       entry.Persona,
				Type:        "personal_note",
				Status:      entry.Stable,
				First:       "2026-06-04",
				Last:        "2026-06-06",
				Text:        "Uses the private room staging checklist for family schedules.",
				Object:      "staging",
				OriginSpace: "private-room",
				Count:       1,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/c6", Day: "2026-06-04", Who: entry.WhoSelf, QuoteRef: refA},
				},
			},
			"pe-syn-kappa-05": {
				ID:     "pe-syn-kappa-05",
				Facet:  entry.People,
				Type:   "role",
				Status: entry.Stable,
				First:  "2026-06-01",
				Last:   "2026-06-08",
				Person: "person:kappa_lumen",
				Text:   "Kappa Lumen coordinates the platform release calendar.",
				Count:  1,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/c7", Day: "2026-06-08", Who: entry.WhoSelf, QuoteRef: refPerson},
				},
			},
			"w-syn-hot-07": {
				ID:     "w-syn-hot-07",
				Facet:  entry.Interaction,
				Grain:  entry.Class,
				Origin: entry.Behavior,
				Type:   "correction",
				Status: entry.Candidate,
				First:  "2026-06-04",
				Last:   "2026-06-04",
				Text:   "Never skip canary checks after schema changes.",
				Object: "canary",
				Count:  1,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/c9", Day: "2026-06-04", Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection, QuoteRef: refHot},
				},
			},
			"w-syn-future-06": {
				ID:     "w-syn-future-06",
				Facet:  entry.Workflow,
				Type:   "workflow_policy",
				Status: entry.Stable,
				First:  "2026-06-11",
				Last:   "2026-06-11",
				Text:   "Post-cutoff workflow entry that must be excluded before 2026-06-11.",
				Object: "staging",
				Count:  1,
				Evidence: []entry.Evidence{
					{Source: entry.SrcAssistant, Ref: "chats/c8", Day: "2026-06-11", Who: entry.WhoSelf, QuoteRef: refA},
				},
			},
		},
	}

	statePath = filepath.Join(dir, "state.json")
	rawSt, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal state: %v", err)
	}
	if err := os.WriteFile(statePath, rawSt, 0o600); err != nil {
		t.Fatalf("write state.json: %v", err)
	}
	// Reload via store.Load to verify automatic read-only QuoteSidecar attachment.
	st, err = store.Load(statePath)
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}

	ls = ledger.NewState()
	ls.Rules["lr-syn-hard-01"] = &ledger.LedgerRule{
		ID:           "lr-syn-hard-01",
		Kind:         ledger.KindRule,
		Status:       ledger.StatusHard,
		HardReason:   ledger.HardUserConfirmed,
		Origin:       ledger.OriginSeedConfirmed,
		ConfirmedBy:  "seed",
		Scope:        "global",
		FirstSeen:    "2026-06-01",
		ConfirmedAt:  "2026-06-02",
		Text:         "Never push unreviewed database migrations to production.",
		CompactText:  "Never push unreviewed database migrations to production.",
		Subjects:     []string{"migration", "production"},
		EvidenceIDs:  []string{"w-syn-deploy-01"},
		DistinctDays: []string{"2026-06-01", "2026-06-05"},
	}
	// Band 0 hot-slot candidate: proposed with direct correction on 2026-06-04 (within 7d of 2026-06-10, expired by 2026-06-20).
	ls.Rules["lr-syn-hot-02"] = &ledger.LedgerRule{
		ID:                 "lr-syn-hot-02",
		Kind:               ledger.KindRule,
		Status:             ledger.StatusProposed,
		Origin:             ledger.OriginExtracted,
		Scope:              "global",
		Polarity:           ledger.PolarityCheck,
		FirstSeen:          "2026-06-04",
		LastEvidenceAt:     "2026-06-04",
		LastViolationAt:    "2026-06-04",
		Text:               "Never skip canary checks after schema changes.",
		CompactText:        "Never skip canary checks after schema changes.",
		Subjects:           []string{"canary", "schema"},
		EvidenceIDs:        []string{"w-syn-hot-07"},
		EvidenceCount:      1,
		DistinctDays:       []string{"2026-06-04"},
		HydratedDays:       []string{"2026-06-04"},
		HydratedWeeks:      []string{"2026-W23"},
		HydratedSceneTypes: []string{entry.SceneAssistantChat},
		ViolationDays:      []string{"2026-06-04"},
		ViolationCount:     1,
		RecentViol14d:      1,
	}

	pt = portrait.New("en")
	pt.GeneratedAt = "2026-06-08T12:00:00Z"
	pt.Day = "2026-06-08"
	pt.DataThrough = "2026-06-08"
	pt.BioOverview = "Synthetic gardener focused on reliable harvests."
	if sec, ok := pt.Section(entry.PortraitDimGuardrails); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID:          "pt-syn-guard-01",
			Dimension:   entry.PortraitDimGuardrails,
			Text:        "Prefers labelled seed packets over unmarked paper bags.",
			Status:      entry.PortraitStatusConfirmed,
			UpdatedAt:   "2026-06-06",
			EvidenceIDs: []string{"w-syn-deploy-01"},
		})
	}
	if sec, ok := pt.Section(entry.PortraitDimHealthLifestyle); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID:          "pt-syn-sens-02",
			Dimension:   entry.PortraitDimHealthLifestyle,
			Text:        "Sensitive personal health routine kept strictly out of standard recall.",
			Status:      entry.PortraitStatusConfirmed,
			Categories:  []string{"health"},
			UpdatedAt:   "2026-06-06",
			EvidenceIDs: []string{"i-syn-brief-02"},
		})
	}
	pt.Normalize()

	ov = &overview.State{Patterns: map[string]*overview.Pattern{}}
	return statePath, st, ls, pt, ov
}

func pageAllFromApp(t *testing.T, a *app) []memsrc.Entry {
	t.Helper()
	var all []memsrc.Entry
	after := ""
	for i := 0; i < 50; i++ {
		res, _, err := a.memoryPage(memsrc.Params{
			Contribution: memorySourceID,
			Limit:        memsrc.MaxLimit,
			After:        after,
		})
		if err != nil {
			t.Fatalf("memoryPage[%d]: %v", i, err)
		}
		all = append(all, res.Entries...)
		if !res.HasMore || res.After == "" {
			break
		}
		after = res.After
	}
	return all
}

func TestV08SingleSourceIsomorphism_BundleVsServe(t *testing.T) {
	// Setting an unrelated env var must have ZERO effect (no env-var dual-track).
	t.Setenv("ENKEEP_AS_OF_DAY", "2020-01-01")

	statePath, st, ls, pt, ov := buildSyntheticX0Fixtures(t)
	v05 := heV05Options{
		Ledger:                 ls,
		Portrait:               pt,
		IncludePeoplePortraits: true,
		Lang:                   "en",
		SourceState:            st,
		PromoteMode:            "active",
	}

	cutoff := "2026-06-11"
	asOf := "2026-06-10" // prevDay(cutoff)

	bundle := buildHeV05DayBundle(st, ov, heFilter{}, cutoff, asOf, v05)
	if bundle.asOfDay != asOf {
		t.Fatalf("bundle.asOfDay = %q, want %q", bundle.asOfDay, asOf)
	}
	// Verify QuoteSidecar propagated through time-sliced daySt.
	if e := bundle.daySt.Entries["w-syn-deploy-01"]; e == nil || bundle.daySt.QuoteOf(e.Evidence[0]) == "" {
		t.Fatalf("daySt failed to resolve externalized quote via QuoteSidecar")
	}
	if bundle.daySt.Entries["w-syn-future-06"] != nil {
		t.Fatalf("post-cutoff entry leaked into daySt")
	}

	bundleRaw := func(b heV05DayBundle) []memsrc.Entry {
		res, _, err := memsrc.HubPageWith(b.daySt, nil, b.extras, memsrc.Params{
			Contribution:  memorySourceID,
			Limit:         memsrc.MaxLimit,
			ResidentBytes: evalBudgetMax,
			AsOfDay:       b.asOfDay,
		})
		memsrc.ClearPagePoolCache()
		if err != nil {
			t.Fatalf("HubPageWith: %v", err)
		}
		return res.Entries
	}
	bundleWire := bundleRaw(bundle)
	bundlePool := collabHubPoolFromBundle(bundle, evalBudgetMax)
	bundle4K := compileV05ResidentLines(bundle.daySt, bundle.extras, evalBudget4K, bundle.asOfDay)

	// Export sliced dir and initialize a real read-only serve app with explicit asOfDay.
	sliceDir := t.TempDir()
	if err := writeCarPreflightDaySliceDir(sliceDir, statePath, cutoff, bundle); err != nil {
		t.Fatalf("writeCarPreflightDaySliceDir: %v", err)
	}

	runServeAt := func(budget int, explicitAsOf string) []memsrc.Entry {
		a := newApp()
		a.asOfDay = explicitAsOf
		a.readOnly = true
		cfgRaw, _ := json.Marshal(map[string]any{
			"pause_background":             true,
			"standing_auto_promote":        "active",
			"resident_bytes":               budget,
			"people_portrait_dual_channel": true,
		})
		in := &ext.Init{
			InitializeParams: wire.InitializeParams{
				Protocol:  ext.Protocol,
				Hub:       wire.HubInfo{Role: "member", Locale: "en"},
				Extension: &wire.ExtensionInfo{ID: "enkeep-memory", DataDir: sliceDir},
				Config:    cfgRaw,
			},
		}
		if _, err := a.init(context.Background(), in, nil); err != nil {
			t.Fatalf("app.init: %v", err)
		}
		defer a.Close()
		return pageAllFromApp(t, a)
	}

	serveWire := runServeAt(evalBudgetMax, asOf)
	servePool := filterHubActivePool(serveWire)
	serve4K := memsrcStandingLines(runServeAt(evalBudget4K, asOf))

	if !memsrcPoolEqual(bundleWire, serveWire) {
		t.Fatalf("raw 16K wire mismatch between buildHeV05DayBundle (%d) and serve (%d)\nbundle IDs: %v\nserve  IDs: %v",
			len(bundleWire), len(serveWire), entryIDList(bundleWire), entryIDList(serveWire))
	}
	if !memsrcPoolEqual(bundlePool, servePool) {
		t.Fatalf("16K Hub pool mismatch between buildHeV05DayBundle (%d) and serve (%d)\nbundle IDs: %v\nserve  IDs: %v",
			len(bundlePool), len(servePool), entryIDList(bundlePool), entryIDList(servePool))
	}
	if !slices.Equal(bundle4K, serve4K) {
		t.Fatalf("4K standing mismatch:\nbundle: %v\nserve:  %v", bundle4K, serve4K)
	}

	// Single-source wire check: sensitive and space-scoped entries stay tagged on wire, gated at Hub visible().
	var sawSensitiveWire, sawSpaceWire bool
	for _, e := range servePool {
		if e.ID == "p-syn-health-03" && len(e.Categories) > 0 {
			sawSensitiveWire = true
			if e.Standing {
				t.Fatalf("sensitive entry must not be marked Standing on wire")
			}
		}
		if e.ID == "p-syn-space-04" && e.OriginSpace == "private-room" {
			sawSpaceWire = true
		}
	}
	if !sawSensitiveWire || !sawSpaceWire {
		t.Fatalf("expected tagged sensitive (%v) and origin_space (%v) entries on wire", sawSensitiveWire, sawSpaceWire)
	}

	// Recall parity through Hub visible() must drop sensitive & origin_space entries identically on both pools.
	_, preHits := hubRecallAll(bundlePool, []string{"staging"}, decisionsQueryMaxBytes)
	_, srvHits := hubRecallAll(servePool, []string{"staging"}, decisionsQueryMaxBytes)
	if !slices.Equal(entryIDList(preHits), entryIDList(srvHits)) {
		t.Fatalf("hubRecallAll mismatch: bundle=%v serve=%v", entryIDList(preHits), entryIDList(srvHits))
	}
	for _, h := range srvHits {
		if !hubVisible(h) {
			t.Fatalf("non-visible entry leaked into standard recall: %+v", h)
		}
	}

	// Verify explicit asOfDay drives Band 0 7-day TTL identically on BOTH raw wire paths:
	// on 2026-06-10 (6 days after 2026-06-04), hot rule lr-syn-hot-02 is standing; on 2026-06-20 (16 days), it expires.
	hasStandingID := func(pool []memsrc.Entry, id string) bool {
		for _, e := range pool {
			if e.ID == id && e.Standing {
				return true
			}
		}
		return false
	}
	if !hasStandingID(bundleWire, "lr-syn-hot-02") || !hasStandingID(serveWire, "lr-syn-hot-02") {
		t.Fatalf("expected Band 0 hot rule lr-syn-hot-02 to stand on asOf=%s (bundle=%v serve=%v)",
			asOf, hasStandingID(bundleWire, "lr-syn-hot-02"), hasStandingID(serveWire, "lr-syn-hot-02"))
	}

	laterAsOf := "2026-06-20"
	bundleLater := buildHeV05DayBundle(st, ov, heFilter{}, cutoff, laterAsOf, v05)
	wireLaterBundle := bundleRaw(bundleLater)
	wireLaterServe := runServeAt(evalBudgetMax, laterAsOf)
	if hasStandingID(wireLaterBundle, "lr-syn-hot-02") || hasStandingID(wireLaterServe, "lr-syn-hot-02") {
		t.Fatalf("expected Band 0 hot rule lr-syn-hot-02 to expire on asOf=%s", laterAsOf)
	}
	if !memsrcPoolEqual(wireLaterBundle, wireLaterServe) {
		t.Fatalf("later asOf=%s wire mismatch between bundle and serve", laterAsOf)
	}
	if !memsrcPoolEqual(collabHubPoolFromBundle(bundleLater, evalBudgetMax), filterHubActivePool(wireLaterServe)) {
		t.Fatalf("later asOf=%s Hub pool mismatch between bundle and serve", laterAsOf)
	}
}

func TestV08ServiceAsOfDayDefaultYesterday(t *testing.T) {
	t.Setenv("ENKEEP_AS_OF_DAY", "1999-12-31")

	a := newApp()
	wantDefault := prevDay(time.Now().Format("2006-01-02"))
	if got := a.serviceAsOfDay(); got != wantDefault {
		t.Fatalf("default serviceAsOfDay() = %q, want %q (must ignore env var)", got, wantDefault)
	}
	a.asOfDay = "2026-05-15"
	if got := a.serviceAsOfDay(); got != "2026-05-15" {
		t.Fatalf("explicit serviceAsOfDay() = %q, want 2026-05-15", got)
	}
}

func TestV08RankAwareDeliveryMetrics(t *testing.T) {
	mkCov := func(ids ...string) map[string]bool {
		m := make(map[string]bool, len(ids))
		for _, id := range ids {
			m[id] = true
		}
		return m
	}

	cases := []DeliveryRankCaseInput{
		{
			// Case 1: Standing hit (r=1, contributes 0 dynamic lines).
			CaseID:          "c1",
			Facets:          []string{"workflow"},
			TargetIDs:       []string{"r1"},
			StandingCovered: mkCov("r1"),
		},
		{
			// Case 2: Layer 2 Entity line 2 hit (r=1; 1/2 dynamic lines match).
			CaseID:      "c2",
			Facets:      []string{"interaction"},
			TargetIDs:   []string{"r2"},
			EntityLines: []map[string]bool{mkCov("noise-a"), mkCov("r2")},
		},
		{
			// Case 3: Layer 2B Entity line 1 hit (r=1; 1/1 dynamic lines match).
			CaseID:      "c3",
			Facets:      []string{"people"},
			TargetIDs:   []string{"r3"},
			EntityLines: []map[string]bool{mkCov("r3")},
		},
		{
			// Case 4: Recall-only hit at 1-based line 7 (EDR=1, PDR@5=0, PDR@10=1, RR=1/7; 1/7 dynamic lines match).
			CaseID:    "c4",
			Facets:    []string{"workflow", "tools"},
			TargetIDs: []string{"r4"},
			RecallLines: []map[string]bool{
				mkCov("n1"), mkCov("n2"), mkCov("n3"), mkCov("n4"), mkCov("n5"), mkCov("n6"), mkCov("r4"),
			},
		},
		{
			// Case 5: Miss across all layers (0/2 dynamic lines match).
			CaseID:      "c5",
			Facets:      []string{"judgement"},
			TargetIDs:   []string{"r5"},
			RecallLines: []map[string]bool{mkCov("n7"), mkCov("n8")},
		},
	}

	m := computeRankAwareDeliveryMetrics(cases)
	if m.CasesWithTargets != 5 || m.DeliveredCount != 4 {
		t.Fatalf("counts: cases=%d delivered=%d, want 5/4", m.CasesWithTargets, m.DeliveredCount)
	}
	if !almostEqual(m.EDR, 0.8, 1e-9) {
		t.Fatalf("EDR = %.6f, want 0.8", m.EDR)
	}
	if !almostEqual(m.PDR5, 0.6, 1e-9) {
		t.Fatalf("PDR@5 = %.6f, want 0.6", m.PDR5)
	}
	if !almostEqual(m.PDR10, 0.8, 1e-9) {
		t.Fatalf("PDR@10 = %.6f, want 0.8", m.PDR10)
	}
	wantMRR := (1.0 + 1.0 + 1.0 + 1.0/7.0 + 0.0) / 5.0
	if !almostEqual(m.MRRDelivery, wantMRR, 1e-9) {
		t.Fatalf("MRR_delivery = %.6f, want %.6f", m.MRRDelivery, wantMRR)
	}
	// Dynamic lines: Case2(2) + Case3(1) + Case4(7) + Case5(2) = 12 total, 3 target hits.
	if m.DynamicTargetLines != 3 || m.DynamicTotalLines != 12 || !almostEqual(m.SNRLines, 0.25, 1e-9) {
		t.Fatalf("SNR_lines = %d/%d (%.6f), want 3/12 (0.25)", m.DynamicTargetLines, m.DynamicTotalLines, m.SNRLines)
	}
	if !(m.PDR5 <= m.PDR10 && m.PDR10 <= m.EDR) {
		t.Fatalf("violated monotonic invariant PDR@5 <= PDR@10 <= EDR: %.4f %.4f %.4f", m.PDR5, m.PDR10, m.EDR)
	}
	if wf, ok := m.ByFacet["workflow"]; !ok || wf.CasesCount != 2 || !almostEqual(wf.EDR, 1.0, 1e-9) || !almostEqual(wf.PDR5, 0.5, 1e-9) {
		t.Fatalf("unexpected workflow facet metrics: %+v", wf)
	}
	if jg, ok := m.ByFacet["judgement"]; !ok || jg.CasesCount != 1 || jg.EDR != 0 {
		t.Fatalf("unexpected judgement facet metrics: %+v", jg)
	}
}

func TestV08DevRollingBuildAndZeroOverlap(t *testing.T) {
	dir := t.TempDir()
	writeSet := func(name string, incs []collabIncident) string {
		p := filepath.Join(dir, name)
		b, err := json.Marshal(collabSet{Incidents: incs})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	anchorPath := writeSet("anchor.json", []collabIncident{
		{ID: "syn-anc-1", Day: "2026-06-01", Source: "feedback", Situation: "Run unit tests before creating a pull request.", PriorMemory: true},
		{ID: "syn-anc-2", Day: "2026-06-05", Source: "transcript", Situation: "Summarize CI failures with exact log lines."},
	})
	rollingPath := writeSet("rolling.json", []collabIncident{
		{ID: "syn-anc-2", Day: "2026-06-05", Source: "transcript", Situation: "Duplicate ID must be dropped cleanly."},
		{ID: "syn-rol-1", Day: "2026-06-12", Source: "transcript", Situation: "Check staging metrics before flipping feature flags.", PriorMemory: true},
	})
	disjointExclPath := filepath.Join(dir, "disjoint-hashes.json")
	disjointManifest := buildDevRollingHashManifest([]collabIncident{
		{ID: "syn-ext-99", Day: "2026-06-20", Situation: "Completely unrelated external evaluation prompt."},
	})
	rawDisjoint, _ := json.Marshal(disjointManifest)
	if err := os.WriteFile(disjointExclPath, rawDisjoint, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Clean build with 0 overlap and valid -after-day.
	outPath := filepath.Join(dir, "dev-rolling.json")
	hashesOut := filepath.Join(dir, "dev-rolling-hashes.json")
	if err := hardevalDevRolling([]string{
		"-anchor-inputs", anchorPath,
		"-rolling-inputs", rollingPath,
		"-after-day", "2026-06-10",
		"-exclude-ids", disjointExclPath,
		"-out", outPath,
		"-export-hashes", hashesOut,
	}); err != nil {
		t.Fatalf("expected clean dev-rolling build, got err: %v", err)
	}
	rawOut, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read out: %v", err)
	}
	var assembled DevRollingOutput
	if err := json.Unmarshal(rawOut, &assembled); err != nil {
		t.Fatalf("parse out: %v", err)
	}
	if assembled.AnchorCount != 2 || assembled.RollingCount != 1 || assembled.TotalCount != 3 ||
		assembled.DisjointReport.DuplicateIDsDropped != 1 || !assembled.DisjointReport.DisjointPass ||
		!assembled.DisjointReport.ZeroDateViolationPass {
		t.Fatalf("unexpected dev-rolling output: %+v", assembled)
	}

	// 2. Overlap via exported SHA-256 hash manifest must be rejected.
	if err := hardevalDevRolling([]string{
		"-anchor-inputs", anchorPath,
		"-exclude-ids", hashesOut,
		"-verify-only",
	}); err == nil || !strings.Contains(err.Error(), "overlap detected") {
		t.Fatalf("expected hash overlap failure, got: %v", err)
	}

	// 3. Overlap via normalized situation hash (different ID, different case/punctuation) must be rejected.
	sitCollisionPath := writeSet("sit-collision.json", []collabIncident{
		{ID: "syn-other-id", Day: "2026-06-15", Situation: "  check staging metrics before flipping feature flags!  "},
	})
	if err := hardevalDevRolling([]string{
		"-anchor-inputs", sitCollisionPath,
		"-exclude-ids", hashesOut,
		"-verify-only",
	}); err == nil || !strings.Contains(err.Error(), "overlap detected") {
		t.Fatalf("expected situation-hash overlap failure, got: %v", err)
	}

	// 4. Rolling case on or before -after-day must be rejected.
	badDatePath := writeSet("bad-date.json", []collabIncident{
		{ID: "syn-rol-early", Day: "2026-06-10", Source: "transcript", Situation: "Early case violating strict after-day bound."},
	})
	if err := hardevalDevRolling([]string{
		"-rolling-inputs", badDatePath,
		"-after-day", "2026-06-10",
		"-verify-only",
	}); err == nil || !strings.Contains(err.Error(), "date-boundary violation") {
		t.Fatalf("expected date-boundary violation, got: %v", err)
	}
}

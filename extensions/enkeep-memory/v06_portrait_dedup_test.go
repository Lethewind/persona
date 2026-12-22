package main

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/graph"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/hubapi"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/people"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// All fixtures in this file are strictly synthetic neutral English placeholders.

func memCacheGenOf(a *app) uint64 {
	a.memCacheMu.RLock()
	defer a.memCacheMu.RUnlock()
	return a.memCache.gen
}

func newV06PR2App(t *testing.T) *app {
	t.Helper()
	a := v4App(t)
	a.openOverview(a.c.St.Dir)
	a.openLedger(a.c.St.Dir)
	a.c.OnPublish = a.onPublish
	return a
}

// waitWarmMemoryPool joins the standalone async pool-warm worker started by a portrait mutation.
// The warm scan reads the live *entry.Entry values through the memory source without taking the
// store lock, so a test that rewrites seeded entry fields directly must wait for the scan to
// finish first; otherwise the race detector reports the concurrent field access.
func waitWarmMemoryPool(t *testing.T, a *app) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		a.warmWG.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("timed out waiting for the async memory pool warm worker")
	}
}

// TestRejectedClaimNeverResurrectsAcrossSeedAndLineageMerge verifies cross-store tombstone persistence:
// rejecting a portrait claim via UI Path A synchronously retires & counter-marks the matching
// ledger rule, increments memCache.gen, drops the guardrail from memory.entries, and prevents
// resurrection even after reworded seed re-import (ledger.AbsorbSeed) and portrait.Build lineage merge.
func TestRejectedClaimNeverResurrectsAcrossSeedAndLineageMerge(t *testing.T) {
	a := newV06PR2App(t)

	const (
		l0ID     = "i-guard-demo-01"
		lgID     = "lg-guard-demo-01"
		ptID     = "pt-guard-demo-01"
		origText = "Pale spots of fallen leaves are frost marks rather than pest damage"
	)

	a.c.St.Lock()
	st := a.c.St.S
	st.ActiveDays = []string{"2026-11-28", "2026-11-29", "2026-12-01"}
	st.Entries[l0ID] = &entry.Entry{
		ID:        l0ID,
		Facet:     entry.Persona,
		Type:      "guardrail",
		Text:      origText,
		Status:    entry.Stable,
		Origin:    entry.Seed,
		LedgerRef: lgID,
		Count:     3,
		Last:      "2026-12-01",
		Verdicts:  []entry.Verdict{{Mark: "right", By: "user", At: "2026-12-01"}},
	}
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules[lgID] = &ledger.LedgerRule{
			ID:              lgID,
			Kind:            ledger.KindGuardrail,
			Scope:           "global",
			Text:            origText,
			CompactText:     "Pale spots of fallen leaves are frost marks",
			Status:          ledger.StatusActive,
			Origin:          ledger.OriginSeedConfirmed,
			GuardrailExempt: true,
			EvidenceCount:   3,
			EvidenceIDs:     []string{l0ID + "@seed@2026-12-01"},
			DistinctDays:    []string{"2026-11-28", "2026-12-01"},
			FirstSeen:       "2026-11-28",
			LastEvidenceAt:  "2026-12-01",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	pt := portrait.New("en")
	pt.GeneratedAt = "2026-12-01T08:00:00Z"
	pt.DataThrough = "2026-12-01"
	if sec, ok := pt.Section(entry.PortraitDimGuardrails); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID:              ptID,
			Dimension:       entry.PortraitDimGuardrails,
			Text:            origText,
			Status:          entry.PortraitStatusConfirmed,
			SourceKind:      portrait.SourceLedgerSynced,
			Confidence:      portrait.ConfidenceHigh,
			GuardrailExempt: true,
			LedgerRef:       lgID,
			EvidenceIDs:     []string{lgID, l0ID},
			UpdatedAt:       "2026-12-01",
		})
	}
	pt.Normalize()
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)

	// Confirm the guardrail is currently exported in memory.entries before rejection.
	resBefore, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage before reject: %v", err)
	}
	foundBefore := false
	for _, e := range resBefore.Entries {
		if e.ID == lgID || strings.Contains(e.Text, "frost marks") {
			foundBefore = true
			break
		}
	}
	if !foundBefore {
		t.Fatalf("expected guardrail in memory.entries before reject; entries=%+v", resBefore.Entries)
	}

	genBefore := memCacheGenOf(a)

	// Execute Path A: UI portrait:reject:<ptID>.
	actionRes, _ := act(t, a, page{Tab: tabStart, Open: "pt:" + ptID}, "portrait:reject:"+ptID, nil, "en")
	if !strings.Contains(actionRes.Toast, "Removed") {
		t.Fatalf("portrait:reject toast = %q", actionRes.Toast)
	}

	// Verify cache invalidation occurred.
	if genAfter := memCacheGenOf(a); genAfter <= genBefore {
		t.Fatalf("memCache.gen did not increment after Path A reject: before=%d after=%d", genBefore, genAfter)
	}

	// Verify ledger rule is synchronously retired with counter sighting and shared tombstone.
	lsAfter := a.ledgerSnapshot()
	lr := lsAfter.Rules[lgID]
	if lr == nil || lr.Status != ledger.StatusRetired {
		t.Fatalf("ledger rule %s not retired by Path A: %+v", lgID, lr)
	}
	if lr.CounterCount < 1 || len(lr.CounterIDs) == 0 {
		t.Fatalf("ledger rule %s missing counter sighting after Path A: %+v", lgID, lr)
	}
	if !lsAfter.IsLineageTombstoned(lgID, []string{l0ID}, origText) {
		t.Fatalf("ledger missing shared lineage tombstone after Path A: %+v", lsAfter.RejectedLineages)
	}

	// Verify portrait claim is rejected and tombstone saved.
	ptAfter := a.portraitLoadedSnapshot()
	if cl, ok := ptAfter.FindClaim(ptID); !ok || cl.Status != entry.PortraitStatusRejected {
		t.Fatalf("portrait claim %s not rejected: ok=%v cl=%+v", ptID, ok, cl)
	}

	// Verify memory.entries exports 0 entries for this guardrail immediately after Path A.
	resAfter, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage after reject: %v", err)
	}
	for _, e := range resAfter.Entries {
		if e.ID == lgID || e.ID == ptID || strings.Contains(e.Text, "frost marks") {
			t.Fatalf("rejected guardrail still exported in memory.entries: %+v", e)
		}
	}
	// The reject action started the async warm-pool scan; join it before rewriting the seeded
	// entry's fields directly, since that scan reads the same Entry values without the store lock.
	waitWarmMemoryPool(t, a)

	// Now simulate reworded seed re-import via ledger.AbsorbSeed + reworded L0 seed entry + portrait.Build lineage merge.
	const rewordedText = "Do not read pale spots of autumn leaves as pest damage or blight"
	var absorbRes ledger.AccountResult
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		absorbRes = ledger.AbsorbSeed(ls, l0ID, "guardrail", rewordedText, "global", "", "2026-12-02", "seed_reimport", true, false, nil, "2026-12-02")
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if !absorbRes.Tombstoned {
		t.Fatalf("expected AbsorbSeed to hit shared lineage tombstone, got %+v", absorbRes)
	}
	if r := a.ledgerSnapshot().Rules[lgID]; r == nil || r.Status != ledger.StatusRetired {
		t.Fatalf("ledger rule resurrected after AbsorbSeed: %+v", r)
	}

	// Reword the L0 seed entry and rebuild portrait with Existing + shared RejectedLineages.
	a.c.St.Lock()
	a.c.St.S.Entries[l0ID].Text = rewordedText
	a.c.St.S.Entries[l0ID].Last = "2026-12-02"
	a.c.Publish()
	snap := a.c.St.ReadProjection(time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC))
	a.c.St.Unlock()
	a.DrainPublish()

	rebuilt := portrait.Build(snap, portrait.BuildOptions{
		Now:              time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		Lang:             "en",
		DataThrough:      "2026-12-02",
		LedgerItems:      a.ledgerResidentItems(snap),
		Existing:         a.portraitLoadedSnapshot(),
		RejectedLineages: a.sharedRejectedLineages(),
	})
	a.setPortrait(rebuilt)

	if sec, ok := rebuilt.Section(entry.PortraitDimGuardrails); ok {
		for _, cl := range sec.Claims {
			if cl.Status != entry.PortraitStatusRejected {
				t.Fatalf("rebuilt guardrail resurrected after reworded seed & lineage merge: %+v", cl)
			}
		}
	}

	// Final verification: memory.entries still exports strictly 0 entries for this guardrail.
	resFinal, _, err := a.memoryPage(memsrc.Params{Contribution: memorySourceID, Limit: 200})
	if err != nil {
		t.Fatalf("memoryPage final: %v", err)
	}
	for _, e := range resFinal.Entries {
		if e.ID == lgID || e.ID == ptID || strings.Contains(e.Text, "frost marks") || strings.Contains(e.Text, "autumn leaves") {
			t.Fatalf("resurrected guardrail leaked into memory.entries after reworded seed & rebuild: %+v", e)
		}
	}
}

// TestDerivedAliasNeverMergesCards verifies derived-alias isolation:
// graph-derived aliases NEVER enter Contact.Aliases, NEVER cause people.NewCardIndex / expandAliasGroup
// to merge two contacts' cards (even when a graph alias collides with another contact's name),
// and only ambiguity-filtered read-only DerivedAliases are surfaced in memory.entries Subjects.
func TestDerivedAliasNeverMergesCards(t *testing.T) {
	st := &store.State{
		Switches: map[string]entry.SwitchSetting{
			entry.K14People:   {Value: "on"},
			entry.K15Inferred: {Value: "on"},
		},
		Contacts: map[string]*entry.Contact{
			"person:alpha": {
				Person:       "person:alpha",
				Name:         "SynthPol Mockel",
				PortraitTier: entry.PortraitTierFocus,
				Score:        90,
				Last:         "2026-12-01",
			},
			"person:beta": {
				Person:       "person:beta",
				Name:         "Rho Fauxley",
				PortraitTier: entry.PortraitTierFocus,
				Score:        80,
				Last:         "2026-12-01",
			},
		},
		Entries: map[string]*entry.Entry{
			"i-p-alpha": {
				ID:     "i-p-alpha",
				Facet:  entry.People,
				Person: "person:alpha",
				Part:   entry.PartFact,
				Text:   "Maintains release pipelines for ServiceAlpha",
				Status: entry.Stable,
				Count:  3,
				Last:   "2026-12-01",
			},
			"i-p-beta": {
				ID:     "i-p-beta",
				Facet:  entry.People,
				Person: "person:beta",
				Part:   entry.PartFact,
				Text:   "Maintains observability dashboards for ServiceBeta",
				Status: entry.Stable,
				Count:  3,
				Last:   "2026-12-01",
			},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-alpha": {
					ID:     "n-alpha",
					Type:   "person",
					Name:   "SynthPol Mockel",
					Status: "active",
					Refs:   []string{"people/alpha"},
					Aliases: []store.Alias{
						// Collides with person:beta's canonical main name -> must be filtered out and NEVER merge cards.
						{Name: "Rho Fauxley", From: "extract"},
						// Globally unique read-only alias -> exported only via DerivedAliases / memory.entries Subjects.
						{Name: "SynthixMockel", From: "extract"},
					},
				},
				"n-beta": {
					ID:     "n-beta",
					Type:   "person",
					Name:   "Rho Fauxley",
					Status: "active",
					Refs:   []string{"people/beta"},
				},
			},
		},
	}

	// 1. CardIndex / ExpandGroup must keep person:alpha and person:beta strictly separate (0 false card merges).
	idx := people.NewCardIndex(people.Input{
		Entries:     st.Entries,
		Contacts:    st.Contacts,
		Merges:      st.PersonMerges,
		GraphMerges: graph.PersonMergesFromGraph(st),
		Switches:    st.Switches,
		Today:       "2026-12-02",
	})
	alphaPersons, alphaAliases, _, _ := idx.ExpandGroup("person:alpha")
	betaPersons, betaAliases, _, _ := idx.ExpandGroup("person:beta")
	if !slices.Equal(alphaPersons, []string{"person:alpha"}) {
		t.Fatalf("person:alpha card group merged unexpectedly: %v", alphaPersons)
	}
	if !slices.Equal(betaPersons, []string{"person:beta"}) {
		t.Fatalf("person:beta card group merged unexpectedly: %v", betaPersons)
	}
	if idx.Key("person:alpha") == idx.Key("person:beta") {
		t.Fatalf("person:alpha and person:beta collapsed to the same card key %q", idx.Key("person:alpha"))
	}
	if len(alphaAliases) != 0 || len(betaAliases) != 0 {
		t.Fatalf("DerivedAliases leaked into card ExpandGroup aliases: alpha=%v beta=%v", alphaAliases, betaAliases)
	}

	// 2. exportPersonPortraitsFromStateWithClaims attaches read-only DerivedAliases without mutating st.Contacts.
	exports := exportPersonPortraitsFromStateWithClaims(st, "2026-12-02", people.DefaultFocusLimit, "en", true, sharedClaimsInput{}, nil)
	if len(st.Contacts["person:alpha"].Aliases) != 0 || len(st.Contacts["person:beta"].Aliases) != 0 {
		t.Fatalf("Contact.Aliases was mutated: alpha=%v beta=%v", st.Contacts["person:alpha"].Aliases, st.Contacts["person:beta"].Aliases)
	}
	if len(exports) != 2 {
		t.Fatalf("expected 2 independent PersonPortraitExports, got %d: %+v", len(exports), exports)
	}

	var alphaExp *entry.PersonPortraitExport
	for i := range exports {
		if exports[i].Person == "person:alpha" {
			alphaExp = &exports[i]
		}
	}
	if alphaExp == nil {
		t.Fatalf("missing person:alpha export: %+v", exports)
	}
	if len(alphaExp.Aliases) != 0 {
		t.Fatalf("DerivedAliases leaked into PersonPortraitExport.Aliases: %v", alphaExp.Aliases)
	}
	if len(alphaExp.DerivedAliases) != 1 || alphaExp.DerivedAliases[0].Token != "SynthixMockel" {
		t.Fatalf("person:alpha DerivedAliases = %+v, want solely [{Token:SynthixMockel}]", alphaExp.DerivedAliases)
	}

	// 3. memory.entries Subjects carries "SynthixMockel" for person:alpha and NEVER carries colliding "Rho Fauxley".
	page, _, err := memsrc.HubPageWith(st, nil, []memsrc.Extra{{PersonPortraits: exports}}, memsrc.Params{Limit: 100})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	foundAlphaFact := false
	for _, e := range page.Entries {
		if e.ID == "person:fact:alpha" {
			foundAlphaFact = true
			if !slices.Contains(e.Subjects, "SynthixMockel") {
				t.Errorf("person:fact:alpha Subjects missing read-only DerivedAlias SynthixMockel: %v", e.Subjects)
			}
			if slices.Contains(e.Subjects, "Rho Fauxley") {
				t.Errorf("colliding alias Rho Fauxley leaked into person:fact:alpha Subjects: %v", e.Subjects)
			}
		}
	}
	if !foundAlphaFact {
		t.Fatalf("person:fact:alpha not found in memory.entries: %+v", page.Entries)
	}
}

// TestFourBidirectionalWritebackPathsAndCacheInvalidation verifies Paths B, C (immediate & queued),
// and D (Hub assistant.entries.changed status=wrong for non-rulebook entries, plus rulebook isolation).
func TestFourBidirectionalWritebackPathsAndCacheInvalidation(t *testing.T) {
	a := newV06PR2App(t)

	// Seed 4 independent lineages for Paths B, C-immediate, C-queued, and D.
	a.c.St.Lock()
	st := a.c.St.S
	st.ActiveDays = []string{"2026-12-01"}
	st.Entries["i-path-b"] = &entry.Entry{
		ID: "i-path-b", Facet: entry.Persona, Type: "guardrail", LedgerRef: "lg-path-b",
		Text: "Path B guardrail text", Status: entry.Stable, Count: 2, Last: "2026-12-01",
	}
	st.Entries["i-path-c1"] = &entry.Entry{
		ID: "i-path-c1", Facet: entry.Persona, Type: "guardrail", LedgerRef: "lg-path-c1",
		Text: "Path C immediate guardrail text", Status: entry.Stable, Count: 2, Last: "2026-12-01",
	}
	st.Entries["i-path-c2"] = &entry.Entry{
		ID: "i-path-c2", Facet: entry.Persona, Type: "guardrail", LedgerRef: "lg-path-c2",
		Text: "Path C queued guardrail text", Status: entry.Stable, Count: 2, Last: "2026-12-01",
	}
	st.Entries["i-path-d"] = &entry.Entry{
		ID: "i-path-d", Facet: entry.Persona, Type: "guardrail", LedgerRef: "lg-path-d",
		Text: "Path D hub wrong guardrail text", Status: entry.Stable, Count: 2, Last: "2026-12-01",
	}
	st.Entries["i-path-d-rb"] = &entry.Entry{
		ID: "i-path-d-rb", Facet: entry.Interaction, Type: "rule", LedgerRef: "lr-path-d-rb",
		Text: "Rulebook isolation check entry", Status: entry.Stable, Count: 2, Last: "2026-12-01",
	}
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()

	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		for _, spec := range []struct{ rid, eid, txt string }{
			{"lg-path-b", "i-path-b", "Path B guardrail text"},
			{"lg-path-c1", "i-path-c1", "Path C immediate guardrail text"},
			{"lg-path-c2", "i-path-c2", "Path C queued guardrail text"},
			{"lg-path-d", "i-path-d", "Path D hub wrong guardrail text"},
			{"lr-path-d-rb", "i-path-d-rb", "Rulebook isolation check entry"},
		} {
			kind := ledger.KindGuardrail
			if strings.HasPrefix(spec.rid, "lr-") {
				kind = ledger.KindRule
			}
			ls.Rules[spec.rid] = &ledger.LedgerRule{
				ID: spec.rid, Kind: kind, Scope: "global", Text: spec.txt,
				Status: ledger.StatusActive, Origin: ledger.OriginExtracted,
				GuardrailExempt: kind == ledger.KindGuardrail,
				EvidenceCount:   2, EvidenceIDs: []string{spec.eid},
				FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
			}
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}

	pt := portrait.New("en")
	pt.GeneratedAt = "2026-12-01T08:00:00Z"
	pt.DataThrough = "2026-12-01"
	gSec, _ := pt.Section(entry.PortraitDimGuardrails)
	for _, spec := range []struct{ pid, rid, eid, txt string }{
		{"pt-path-b", "lg-path-b", "i-path-b", "Path B guardrail text"},
		{"pt-path-c1", "lg-path-c1", "i-path-c1", "Path C immediate guardrail text"},
		{"pt-path-c2", "lg-path-c2", "i-path-c2", "Path C queued guardrail text"},
		{"pt-path-d", "lg-path-d", "i-path-d", "Path D hub wrong guardrail text"},
	} {
		gSec.Claims = append(gSec.Claims, portrait.PortraitClaim{
			ID: spec.pid, Dimension: entry.PortraitDimGuardrails, Text: spec.txt,
			Status: entry.PortraitStatusConfirmed, SourceKind: portrait.SourceLedgerSynced,
			Confidence: portrait.ConfidenceHigh, GuardrailExempt: true,
			LedgerRef: spec.rid, EvidenceIDs: []string{spec.rid, spec.eid},
		})
	}
	pt.Normalize()
	if err := portrait.Save(a.c.St.Dir, pt); err != nil {
		t.Fatal(err)
	}
	a.setPortrait(pt)

	// Helper asserting a portrait claim is rejected or purged by light refresh AND tombstoned (0 active export).
	assertPortraitRejected := func(pathLabel, pid, rid, eid string) {
		t.Helper()
		a.DrainPublish()
		cur := a.portraitLoadedSnapshot()
		if cur == nil {
			t.Fatalf("%s portrait snapshot missing", pathLabel)
		}
		if cl, ok := cur.FindClaim(pid); ok && cl.Status != entry.PortraitStatusRejected {
			t.Fatalf("%s did not reject matching portrait claim: %+v", pathLabel, cl)
		}
		if !cur.IsLineageTombstoned(rid, []string{eid}, "") {
			t.Fatalf("%s missing shared lineage tombstone in portrait for (%s, %s): %+v", pathLabel, rid, eid, cur.RejectedLineages)
		}
		for _, cl := range cur.ExportView().Claims {
			if cl.ID == pid || slices.Contains(cl.EvidenceIDs, rid) || slices.Contains(cl.EvidenceIDs, eid) {
				t.Fatalf("%s rejected claim still leaked in PortraitExportView: %+v", pathLabel, cl)
			}
		}
	}

	// --- Path B: UI ledger:retire:lg-path-b ---
	genB := memCacheGenOf(a)
	_, _ = act(t, a, page{Tab: tabStart, Open: "lr:lg-path-b"}, "ledger:retire:lg-path-b", nil, "en")
	if memCacheGenOf(a) <= genB {
		t.Fatalf("Path B did not invalidate memory caches")
	}
	if a.ledgerSnapshot().Rules["lg-path-b"].Status != ledger.StatusRetired {
		t.Fatalf("Path B did not retire ledger rule")
	}
	assertPortraitRejected("Path B", "pt-path-b", "lg-path-b", "i-path-b")

	// --- Path C (immediate): enkeep_mark_wrong via markWrongTool ---
	genC1 := memCacheGenOf(a)
	rawC1, _ := json.Marshal(map[string]any{
		"ids":    []string{"memory-extension:i-path-c1"},
		"reason": "misclassified prompt instruction",
	})
	if out, err := a.markWrongTool(context.Background(), rawC1); err != nil || !strings.Contains(out, "Marked wrong: 1") {
		t.Fatalf("Path C immediate failed: out=%q err=%v", out, err)
	}
	if memCacheGenOf(a) <= genC1 {
		t.Fatalf("Path C immediate did not invalidate memory caches")
	}
	if a.c.St.S.Entries["i-path-c1"].Live() {
		t.Fatalf("Path C immediate did not mark L0 entry wrong")
	}
	if a.ledgerSnapshot().Rules["lg-path-c1"].Status != ledger.StatusRetired {
		t.Fatalf("Path C immediate did not retire matching ledger rule")
	}
	assertPortraitRejected("Path C immediate", "pt-path-c1", "lg-path-c1", "i-path-c1")

	// --- Path C (queued): queueMarks + applyMarks ---
	genC2 := memCacheGenOf(a)
	a.marksMu.Lock()
	qb, _ := json.Marshal([]queuedMark{{IDs: []string{"i-path-c2"}, Reason: "queued wrong mark", At: "2026-12-02T00:00:00Z"}})
	if err := os.WriteFile(a.marksPath(), qb, 0o600); err != nil {
		a.marksMu.Unlock()
		t.Fatal(err)
	}
	a.marksMu.Unlock()
	a.applyMarks(context.Background())
	if memCacheGenOf(a) <= genC2 {
		t.Fatalf("Path C queued did not invalidate memory caches")
	}
	if a.c.St.S.Entries["i-path-c2"].Live() {
		t.Fatalf("Path C queued did not mark L0 entry wrong")
	}
	if a.ledgerSnapshot().Rules["lg-path-c2"].Status != ledger.StatusRetired {
		t.Fatalf("Path C queued did not retire matching ledger rule")
	}
	assertPortraitRejected("Path C queued", "pt-path-c2", "lg-path-c2", "i-path-c2")

	// --- Path D: Hub assistant.entries.changed(status="wrong", rulebook="") ---
	genD := memCacheGenOf(a)
	evPayload, _ := json.Marshal(map[string]any{
		"id":        "hub-ev-1",
		"record_id": "memory-extension:lg-path-d",
		"status":    "wrong",
		"rulebook":  "",
		"reason":    "owner marked wrong in hub",
	})
	if _, err := a.event(context.Background(), hubapi.LedgerChanged, evPayload); err != nil {
		t.Fatalf("Path D event handler returned error: %v", err)
	}
	if memCacheGenOf(a) <= genD {
		t.Fatalf("Path D did not invalidate memory caches")
	}
	if a.ledgerSnapshot().Rules["lg-path-d"].Status != ledger.StatusRetired {
		t.Fatalf("Path D did not retire matching ledger rule")
	}
	if a.c.St.S.Entries["i-path-d"].Live() {
		t.Fatalf("Path D did not mark directly-linked L0 entry wrong")
	}
	assertPortraitRejected("Path D", "pt-path-d", "lg-path-d", "i-path-d")

	// Verify Path D ignores managed rulebook events (rulebook != "") for local user rules.
	rbPayload, _ := json.Marshal(map[string]any{
		"id":        "hub-ev-rb",
		"record_id": "memory-extension:lr-path-d-rb",
		"status":    "wrong",
		"rulebook":  "managed-common",
	})
	if _, err := a.event(context.Background(), hubapi.LedgerChanged, rbPayload); err != nil {
		t.Fatalf("Path D rulebook event error: %v", err)
	}
	if a.ledgerSnapshot().Rules["lr-path-d-rb"].Status != ledger.StatusActive {
		t.Fatalf("managed rulebook event unexpectedly retired local rule: %+v", a.ledgerSnapshot().Rules["lr-path-d-rb"])
	}
}

// TestHealthPageTombstoneCollateralObservability verifies tombstone collateral observability on the health page:
//   - 0 collateral hits -> positive badge "正常 (连坐 0)" and no [ALERT] line.
//   - >0 collateral hits (shared EvidenceID hitting a non-origin rule & claim) -> danger badge
//     "告警 · 连坐 N" and [ALERT] warning naming the collateral IDs, passing wire.CheckView.
func TestHealthPageTombstoneCollateralObservability(t *testing.T) {
	a := newV06PR2App(t)

	a.c.St.Lock()
	a.c.St.S.ActiveDays = []string{"2026-12-01"}
	a.c.Publish()
	a.c.St.Unlock()
	a.DrainPublish()

	// Case 1: 1-to-1 origin tombstone (0 collateral).
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lg-origin"] = &ledger.LedgerRule{
			ID: "lg-origin", Kind: ledger.KindGuardrail, Scope: "global",
			Text: "Origin rule text", Status: ledger.StatusActive,
			EvidenceIDs: []string{"i-ev-shared"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		ls.RetireByLineage("lg-origin", []string{"i-ev-shared"}, "Origin rule text", "ledger_retire", "2026-12-02", "retired")
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	pt := portrait.New("zh-Hans")
	pt.DataThrough = "2026-12-01"
	if sec, ok := pt.Section(entry.PortraitDimGuardrails); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID: "pt-origin", Dimension: entry.PortraitDimGuardrails, Text: "Origin rule text",
			Status: entry.PortraitStatusConfirmed, LedgerRef: "lg-origin",
			EvidenceIDs: []string{"lg-origin", "i-ev-shared"},
		})
	}
	pt.RejectByLineage("lg-origin", []string{"i-ev-shared"}, "Origin rule text", "ledger_retire", "2026-12-02", "retired")
	a.setPortrait(pt)

	hvClean, err := a.health(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatalf("health (clean): %v", err)
	}
	if err := wire.CheckView(hvClean); err != nil {
		t.Fatalf("health view (clean) failed CheckView: %v", err)
	}
	bClean, _ := json.Marshal(hvClean)
	sClean := string(bClean)
	if !strings.Contains(sClean, "共享血缘墓碑状态") || !strings.Contains(sClean, "正常 (连坐 0)") {
		t.Fatalf("clean health view missing normal tombstone status: %s", sClean)
	}
	if strings.Contains(sClean, "[ALERT]") {
		t.Fatalf("clean health view unexpectedly contained [ALERT]: %s", sClean)
	}

	// Case 2: Add non-origin ledger rule lr-collat AND non-origin portrait claim pt-collat sharing i-ev-shared -> collateral = 2.
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-collat"] = &ledger.LedgerRule{
			ID: "lr-collat", Kind: ledger.KindRule, Scope: "global",
			Text: "Distinct rule sharing evidence", Status: ledger.StatusRetired,
			EvidenceIDs: []string{"i-ev-shared", "i-ev-other"}, FirstSeen: "2026-12-01", LastEvidenceAt: "2026-12-01",
		}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if sec, ok := pt.Section(entry.PortraitDimValuesBeliefs); ok {
		sec.Claims = append(sec.Claims, portrait.PortraitClaim{
			ID: "pt-collat", Dimension: entry.PortraitDimValuesBeliefs,
			Text: "Distinct belief sharing evidence", Status: entry.PortraitStatusRejected,
			EvidenceIDs: []string{"i-ev-shared"},
		})
	}
	pt.Normalize()
	a.setPortrait(pt)

	hvAlert, err := a.health(context.Background(), &ext.UIRequest{})
	if err != nil {
		t.Fatalf("health (alert): %v", err)
	}
	if err := wire.CheckView(hvAlert); err != nil {
		t.Fatalf("health view (alert) failed CheckView: %v", err)
	}
	bAlert, _ := json.Marshal(hvAlert)
	sAlert := string(bAlert)
	for _, want := range []string{"共享血缘墓碑状态", "告警 · 连坐 2", "[ALERT]", "lr-collat", "pt-collat"} {
		if !strings.Contains(sAlert, want) {
			t.Errorf("alert health view missing %q: %s", want, sAlert)
		}
	}
}

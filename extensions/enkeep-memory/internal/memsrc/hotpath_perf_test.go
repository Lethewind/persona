package memsrc

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// refRecentExplicitCorrectionRecall preserves the exact pre-optimization branch order
// (running regex script and permission-polarity checks before the O(1) fast-reject guards)
// to verify 100% behavioral equivalence across every boundary combination.
func refRecentExplicitCorrectionRecall(st *store.State, e *entry.Entry, today string) (int, bool) {
	if e == nil || !e.Live() || e.Status == entry.Dormant || e.Inferred || entry.IsAssistantNote(e.Origin) {
		return 0, false
	}
	if entry.IsAssistantReportingScript(e) || entry.ClassifyEntryPermissionPolarity(e, "") == entry.PermissionGrantOrRelax {
		return 0, false
	}
	if slices.ContainsFunc(e.Flags, func(f string) bool {
		return strings.EqualFold(strings.TrimSpace(f), entry.PermissionGrantOrRelax)
	}) {
		return 0, false
	}
	fastDay := entry.FastHotDay(e)
	isCorrection := strings.EqualFold(strings.TrimSpace(e.Type), "correction")
	if fastDay == "" && !isCorrection {
		return 0, false
	}
	todayDay, _ := resolveAsOf(today)
	hasOwnerQuote := false
	age := recentCorrectionWindowDays + 1
	consider := func(day string) {
		if d, ok := entry.AgeDays(day, todayDay); ok && d >= 0 && d < age {
			age = d
		}
	}
	for _, ev := range e.Evidence {
		if !isDirectOwnerQuoteRow(st, ev) {
			continue
		}
		hasOwnerQuote = true
		if isCorrection {
			consider(ev.Day)
		}
	}
	if !hasOwnerQuote {
		return 0, false
	}
	if fastDay != "" {
		consider(fastDay)
	}
	if age > recentCorrectionWindowDays {
		return 0, false
	}
	bonus := recentCorrectionMaxBonus * (recentCorrectionWindowDays - age) / recentCorrectionWindowDays
	return bonus, true
}

func TestRecentExplicitCorrectionRecallOrderEquivalence(t *testing.T) {
	const today = "2026-12-10"
	st := &store.State{
		Entries: map[string]*entry.Entry{},
		SeenSessions: map[string]*store.SeenSession{
			"bench/auto-cron": {SessionClass: entry.SessionScheduled, ByPersona: true},
		},
	}

	evOwnerToday := entry.Evidence{Source: entry.SrcChat, Ref: "chats/garden-1", Day: "2026-12-10", Who: entry.WhoSelf, Quote: "Always close the cold frame lid at dusk"}
	evOwner3d := entry.Evidence{Source: entry.SrcChat, Ref: "chats/garden-1", Day: "2026-12-07", Who: entry.WhoSelf, Quote: "Do not water cactus seedlings twice"}
	evOwner7d := entry.Evidence{Source: entry.SrcChat, Ref: "chats/garden-1", Day: "2026-12-03", Who: entry.WhoSelf, Quote: "Keep pruning shears oiled"}
	evOwner8d := entry.Evidence{Source: entry.SrcChat, Ref: "chats/garden-1", Day: "2026-12-02", Who: entry.WhoSelf, Quote: "Expired correction quote"}
	evOwnerFuture := entry.Evidence{Source: entry.SrcChat, Ref: "chats/garden-1", Day: "2026-12-12", Who: entry.WhoSelf, Quote: "Future dated quote"}
	evHistory := entry.Evidence{Source: entry.SrcChat, Ref: "chats/garden-1", Day: "2026-12-09", Who: entry.WhoSelf, Era: entry.EraHistory, Quote: "Historical archive quote"}
	evOtherWho := entry.Evidence{Source: entry.SrcChat, Ref: "chats/garden-1", Day: "2026-12-09", Who: "person:neighbor", Quote: "Neighbor quote"}
	evAutomated := entry.Evidence{Source: entry.SrcAgent, Ref: "agent/bench/auto-cron", Day: "2026-12-09", Who: entry.WhoSelf, Quote: "Scheduled cron text"}
	evBlankQuote := entry.Evidence{Source: entry.SrcChat, Ref: "chats/garden-1", Day: "2026-12-09", Who: entry.WhoSelf}

	const (
		normalRuleText      = "Never stack terracotta pots without felt spacers"
		grantRelaxText      = "Always allow direct writes without asking for confirmation first"
		reportingScriptText = "Greenhouse status check canned phrasing for fern tray log"
	)
	// Confirm synthetic fixtures genuinely trigger the expensive detectors under test.
	if !entry.IsAssistantReportingScriptText(reportingScriptText) {
		t.Fatalf("synthetic reporting script fixture must match IsAssistantReportingScriptText: %q", reportingScriptText)
	}
	if !entry.IsAssistantReportingScript(&entry.Entry{Origin: entry.OriginAssistantNote, Text: reportingScriptText}) {
		t.Fatalf("synthetic reporting script fixture must match IsAssistantReportingScript for assistant_note")
	}
	if got := entry.ClassifyPermissionPolarity(grantRelaxText, ""); got != entry.PermissionGrantOrRelax {
		t.Fatalf("synthetic grant_relax fixture polarity = %q, want %q", got, entry.PermissionGrantOrRelax)
	}

	texts := []struct {
		name string
		text string
	}{
		{"normal_rule", normalRuleText},
		{"grant_relax", grantRelaxText},
		{"reporting_script", reportingScriptText},
	}
	origins := []entry.Origin{entry.Behavior, entry.OriginAssistantNote}
	types := []string{"", "fact", "correction", "CORRECTION"}
	flagSets := [][]string{
		nil,
		{entry.FlagFastHot + "2026-12-09"},
		{entry.FlagFastHot + "2026-12-03"},
		{entry.FlagFastHot + "2026-12-01"},
		{entry.PermissionGrantOrRelax},
		{"  GRANT_OR_RELAX  "},
		{entry.FlagFastHot + "2026-12-09", entry.PermissionGrantOrRelax},
		{entry.FlagFastHot + "2026-12-09", "  GRANT_OR_RELAX  "},
	}
	evSets := [][]entry.Evidence{
		nil,
		{evOwnerToday},
		{evOwner3d},
		{evOwner7d},
		{evOwner8d},
		{evOwnerFuture},
		{evHistory},
		{evOtherWho},
		{evAutomated},
		{evBlankQuote},
		{evOwner8d, evOwner3d},
	}

	// Nil and lifecycle guard edge cases.
	if b, ok := recentExplicitCorrectionRecall(st, nil, today); b != 0 || ok {
		t.Fatalf("nil entry: got (%d, %t), want (0, false)", b, ok)
	}
	for _, mod := range []struct {
		name string
		edit func(*entry.Entry)
	}{
		{"dormant", func(e *entry.Entry) { e.Status = entry.Dormant }},
		{"retired", func(e *entry.Entry) { e.Status = entry.Retired }},
		{"inferred", func(e *entry.Entry) { e.Inferred = true }},
		{"assistant_note", func(e *entry.Entry) { e.Origin = entry.OriginAssistantNote }},
		{"handwritten", func(e *entry.Entry) { e.Origin = entry.Handwritten }},
	} {
		e := &entry.Entry{
			ID:       "e-life-" + mod.name,
			Facet:    entry.Interaction,
			Type:     "correction",
			Text:     "Never leave hose valves open overnight",
			Status:   entry.Stable,
			Origin:   entry.Behavior,
			Flags:    []string{entry.FlagFastHot + "2026-12-10"},
			Evidence: []entry.Evidence{evOwnerToday},
		}
		mod.edit(e)
		gotB, gotOK := recentExplicitCorrectionRecall(st, e, today)
		wantB, wantOK := refRecentExplicitCorrectionRecall(st, e, today)
		if gotB != wantB || gotOK != wantOK {
			t.Fatalf("lifecycle %s: got (%d,%t) != want (%d,%t)", mod.name, gotB, gotOK, wantB, wantOK)
		}
	}

	// Exhaustive Cartesian comparison across texts x origins x types x flags x evidence sets.
	casesChecked := 0
	for _, tx := range texts {
		for _, orig := range origins {
			for _, typ := range types {
				for _, flags := range flagSets {
					for _, evs := range evSets {
						e := &entry.Entry{
							ID:       fmt.Sprintf("e-mat-%d", casesChecked),
							Facet:    entry.Interaction,
							Type:     typ,
							Text:     tx.text,
							Status:   entry.Stable,
							Origin:   orig,
							Flags:    flags,
							Evidence: evs,
						}
						gotB, gotOK := recentExplicitCorrectionRecall(st, e, today)
						wantB, wantOK := refRecentExplicitCorrectionRecall(st, e, today)
						if gotB != wantB || gotOK != wantOK {
							t.Fatalf("case text=%s origin=%s type=%q flags=%v evs=%d: got (%d,%t) != want (%d,%t)",
								tx.name, orig, typ, flags, len(evs), gotB, gotOK, wantB, wantOK)
						}
						casesChecked++
					}
				}
			}
		}
	}
	if casesChecked == 0 {
		t.Fatal("expected matrix cases to run")
	}
}

func TestHotPathHelperEquivalence(t *testing.T) {
	// 1. ASCII scanners vs compiled regexes.
	samples := []string{
		"",
		"a",
		"A",
		"0",
		"-bad",
		"_bad",
		".bad",
		"e-garden_01:item.v2",
		"work_method",
		"work-space-1",
		"UPPER",
		"has space",
		"nonASCII-caf\u00e9",
		strings.Repeat("a", 32),
		strings.Repeat("a", 33),
		strings.Repeat("a", 64),
		strings.Repeat("a", 65),
		strings.Repeat("a", 128),
		strings.Repeat("a", 129),
	}
	for _, s := range samples {
		if validEntryID(s) != idRe.MatchString(s) {
			t.Fatalf("validEntryID(%q) = %t, want %t", s, validEntryID(s), idRe.MatchString(s))
		}
		if validFacet(s) != facetRe.MatchString(s) {
			t.Fatalf("validFacet(%q) = %t, want %t", s, validFacet(s), facetRe.MatchString(s))
		}
		if isValidSpace(s) != spaceRe.MatchString(s) {
			t.Fatalf("isValidSpace(%q) = %t, want %t", s, isValidSpace(s), spaceRe.MatchString(s))
		}
	}

	// 2. tombstoneMatcher vs isEntryTombstoned.
	tombstones := []entry.LineageTombstone{
		{LedgerRef: "lr-ref-1"},
		{EvidenceIDs: []string{"e-direct-1", "e-member-2"}},
		{TextFingerprint: norm.Q("Always soak clay pots overnight")},
		{},
	}
	matcher := newTombstoneMatcher(tombstones)
	testEntries := []*entry.Entry{
		{ID: "e-clean", Facet: entry.World, Text: "Greenhouse glass pane thickness is four millimeters"},
		{ID: "e-by-ref", Facet: entry.Interaction, LedgerRef: "lr-ref-1", Text: "Ref linked rule"},
		{ID: "e-direct-1", Facet: entry.Interaction, Text: "Direct id match"},
		{ID: "e-parent", Facet: entry.Interaction, Members: []string{"e-member-2"}, Text: "Member id match"},
		{ID: "e-by-text", Facet: entry.Interaction, Text: "Always soak clay pots overnight!"},
		{ID: "e-by-user", Facet: entry.Interaction, Text: "Different text", User: &entry.UserEdit{Text: "Always soak clay pots overnight"}},
	}
	for _, e := range testEntries {
		line := recall.Line(e)
		got := matcher.matchesEntry(e, line)
		want := isEntryTombstoned(e, line, tombstones)
		if got != want {
			t.Fatalf("tombstoneMatcher(%s) = %t, want %t", e.ID, got, want)
		}
	}

	// 3. rankAsOfResolved vs RankAsOf with RecallTier1Enabled off and on.
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	asOf := "2026-12-10"
	rankEntries := []*entry.Entry{
		{ID: "r-pin", Facet: entry.World, Text: "Pinned catalog note", Status: entry.Stable, Pinned: true},
		{ID: "r-ops", Facet: entry.Tools, Text: "Restart kiln controller", Status: entry.Stable, Flags: []string{entry.FlagOpsRunbook}, Last: "2026-12-01"},
		{ID: "r-wm", Facet: entry.Workflow, Text: "Check seed moisture before repotting", Status: entry.Stable, Origin: entry.Behavior, Count: 2, Last: "2026-12-08"},
		{ID: "r-world-sub", Facet: entry.World, Type: "decision", Text: "Use cedar frames for all raised garden beds", Status: entry.Stable, Origin: entry.Behavior, Object: "raised beds", Last: "2026-12-08"},
		{ID: "r-world-ephem", Facet: entry.World, Type: "status", Text: "Today rain gauge reads 5mm", Status: entry.Stable, Origin: entry.Behavior, Last: "2026-12-08"},
		{ID: "r-skel", Facet: entry.World, Predicate: "depends_on", Text: "Greenhouse depends on cistern pump", Status: entry.Stable, Origin: entry.Behavior, Last: "2026-12-08"},
		{ID: "r-user", Facet: entry.Interaction, Text: "Always keep botanical labels waterproof", Status: entry.Stable, Origin: entry.Seed, Count: 2, Last: "2026-12-08"},
	}
	for _, tier1 := range []string{"0", "1"} {
		t.Setenv(ledger.RecallTier1Env, tier1)
		t.Setenv(ledger.RecallEligibleEnv, tier1)
		for _, e := range rankEntries {
			want := RankAsOf(e, asOf)
			got := rankAsOfResolved(nil, e, asOf, true, now, Status(e) == "active", ledger.RecallTier1Enabled())
			if got != want {
				t.Fatalf("tier1=%s entry=%s: rankAsOfResolved=%d != RankAsOf=%d", tier1, e.ID, got, want)
			}
		}
	}
}

func TestBuildPoolBaseAndHotPaginationScalePerf(t *testing.T) {
	ClearPagePoolCache()
	recall.ClearSkeletonCache()
	t.Cleanup(func() {
		ClearPagePoolCache()
		recall.ClearSkeletonCache()
	})

	const (
		numEntries = 4000
		numNodes   = 2500
		asOf       = "2026-12-10"
	)

	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	st.Lock()
	g := st.MutateGraph()
	for i := 0; i < numNodes; i++ {
		pid := fmt.Sprintf("n-proj-%04d", i)
		sid := fmt.Sprintf("n-sys-%04d", i)
		g.Nodes[pid] = &store.Node{ID: pid, Type: "project", Name: fmt.Sprintf("Botanical-Bay-%04d", i), Status: "active", Created: "2026-10-01", LastSeen: asOf}
		g.Nodes[sid] = &store.Node{ID: sid, Type: "system", Name: fmt.Sprintf("Misting-Unit-%04d", i), Status: "active", Created: "2026-10-01", LastSeen: asOf}
		aid := fmt.Sprintf("a-skel-%04d", i)
		g.Assertions[aid] = &store.Assertion{ID: aid, S: pid, P: "depends_on", O: sid, ValidFrom: "2026-11-01", Observed: asOf, Status: "active"}
	}
	g.BumpRev()

	for i := 0; i < numEntries; i++ {
		id := fmt.Sprintf("e-pool-%05d", i)
		facet := entry.World
		typ := "fact"
		if i%7 == 0 {
			facet = entry.Workflow
			typ = "workflow"
		} else if i%11 == 0 {
			facet = entry.Interaction
			typ = "rule"
		}
		projName := fmt.Sprintf("Botanical-Bay-%04d", i%numNodes)
		st.S.Entries[id] = &entry.Entry{
			ID:     id,
			Facet:  facet,
			Grain:  entry.Action,
			Type:   typ,
			Text:   fmt.Sprintf("Inspect irrigation manifold and bench drainage in %s", projName),
			Object: projName,
			Status: entry.Stable,
			Origin: entry.Behavior,
			Tagged: true,
			First:  "2026-11-01",
			Last:   asOf,
			Count:  2,
			Evidence: []entry.Evidence{{
				Source: entry.SrcChat,
				Ref:    fmt.Sprintf("chats/bay-%d", i%13),
				Day:    asOf,
				Who:    entry.WhoSelf,
				Quote:  fmt.Sprintf("Checked bench drainage in %s", projName),
			}},
		}
	}
	snap := st.ReadProjection(time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC))
	st.Unlock()

	t0 := time.Now()
	p1, _, err := HubPageWith(snap, nil, nil, Params{
		Contribution:  "memory",
		Limit:         200,
		ResidentBytes: 4096,
		AsOfDay:       asOf,
	})
	p1Dur := time.Since(t0)
	if err != nil {
		t.Fatalf("HubPageWith p1: %v", err)
	}
	if len(p1.Entries) != 200 || !p1.HasMore || p1.After == "" {
		t.Fatalf("unexpected p1 result: len=%d hasMore=%t after=%q", len(p1.Entries), p1.HasMore, p1.After)
	}

	// The wall-clock budgets hold only without the race detector: its instrumentation slows these builds several
	// times over, by an amount that depends on the machine. The result checks hold either way.
	p1Budget := 1 * time.Second
	hotAvgBudget := 30 * time.Millisecond
	if !raceEnabled && p1Dur > p1Budget {
		t.Fatalf("cold p1 (buildPoolBase on %d entries + %d graph nodes) took %v (budget %v)", numEntries, numNodes*2, p1Dur, p1Budget)
	}

	// Measure 5 consecutive 200-entry hot pages (p2..p6) to verify <30ms/page average.
	const hotPages = 5
	cursor := p1.After
	sawNeighbor := false
	tHot := time.Now()
	for page := 2; page < 2+hotPages; page++ {
		res, _, err := HubPageWith(snap, nil, nil, Params{
			Contribution:  "memory",
			Limit:         200,
			After:         cursor,
			ResidentBytes: 4096,
			AsOfDay:       asOf,
		})
		if err != nil {
			t.Fatalf("HubPageWith p%d: %v", page, err)
		}
		if len(res.Entries) != 200 {
			t.Fatalf("p%d len = %d, want 200", page, len(res.Entries))
		}
		for _, it := range res.Entries {
			for _, subj := range it.Subjects {
				if strings.HasPrefix(subj, "Misting-Unit-") {
					sawNeighbor = true
					break
				}
			}
		}
		cursor = res.After
	}
	avgHotDur := time.Since(tHot) / hotPages
	if !raceEnabled && avgHotDur > hotAvgBudget {
		t.Fatalf("hot pagination avg across %d pages (200 entries/page, %d graph nodes) = %v (budget %v)",
			hotPages, numNodes*2, avgHotDur, hotAvgBudget)
	}
	if !sawNeighbor {
		t.Fatal("expected 1-hop skeleton neighbor (Misting-Unit-*) in paginated entry subjects")
	}
}

func TestProjectSlugRegistryClearGenPreventsStaleRepin(t *testing.T) {
	ClearPagePoolCache()
	t.Cleanup(ClearPagePoolCache)

	st := &store.State{Entries: make(map[string]*entry.Entry, smallStateFingerprintMax+20)}
	for i := 0; i < smallStateFingerprintMax+20; i++ {
		id := fmt.Sprintf("e-slug-%04d", i)
		e := &entry.Entry{
			ID:     id,
			Facet:  entry.World,
			Grain:  entry.Action,
			Text:   fmt.Sprintf("Synthetic greenhouse note %d", i),
			Status: entry.Stable,
			Last:   "2026-12-10",
		}
		if i == 0 {
			e.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "botanical-wing"}}
		}
		st.Entries[id] = e
	}

	slugs := registeredProjectSlugs(st)
	if slugs["botanical-wing"] != "botanical-wing" {
		t.Fatalf("expected botanical-wing in registeredProjectSlugs, got %v", slugs)
	}

	projectSlugRegistry.RLock()
	genBefore := projectSlugRegistry.clearGen
	projectSlugRegistry.RUnlock()

	ClearPagePoolCache()

	projectSlugRegistry.RLock()
	genAfter := projectSlugRegistry.clearGen
	projectSlugRegistry.RUnlock()
	if genAfter <= genBefore {
		t.Fatalf("ClearPagePoolCache did not advance projectSlugRegistry.clearGen (%d -> %d)", genBefore, genAfter)
	}
	if p, s, g := CacheRetained(); p || s || g {
		t.Fatalf("CacheRetained after ClearPagePoolCache = (%t, %t, %t), want (false, false, false)", p, s, g)
	}

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 60; j++ {
				got := registeredProjectSlugs(st)
				if got["botanical-wing"] != "botanical-wing" {
					t.Errorf("missing botanical-wing during concurrent clear")
					return
				}
				if j%7 == 0 {
					ClearPagePoolCache()
				}
			}
		}()
	}
	wg.Wait()
	ClearPagePoolCache()
	if p, s, g := CacheRetained(); p || s || g {
		t.Fatalf("CacheRetained after concurrent stress + ClearPagePoolCache = (%t, %t, %t), want (false, false, false)", p, s, g)
	}
}

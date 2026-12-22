package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/exitaudit"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/recall"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func refProbeYieldedRecallDirect(st *store.State, src offlineExitSources, claimsIn sharedClaimsInput, today string, yieldStats *memsrc.StandingYieldStats) *yieldedRecallProbe {
	out := &yieldedRecallProbe{MissedIDs: []string{}}
	if st == nil || yieldStats == nil || len(yieldStats.YieldedIDsByTier) == 0 {
		return out
	}
	seen := map[string]bool{}
	tiers := []string{
		memsrc.YieldTierPrimarilyElsewhere,
		memsrc.YieldTierNoEvidenceHere,
	}
	for _, tierKey := range tiers {
		for _, rawID := range yieldStats.YieldedIDsByTier[tierKey] {
			id := strings.TrimSpace(rawID)
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			out.Probed++

			targetIDs, backing := resolveYieldedProbeBacking(st, id, src)
			matched := false
			if tierKey == memsrc.YieldTierPrimarilyElsewhere {
				places := extractYieldedLimitedPlaces(id, backing, src, claimsIn)
				for _, place := range places {
					res := recall.Search(st, recall.Query{
						Text:  place,
						Limit: recall.MostLimit,
						Today: today,
					})
					if recallResultHitsAny(res, targetIDs) {
						matched = true
						break
					}
				}
				if !matched {
					cue := probeYieldedTopicCue(id, backing, src)
					if cue != "" {
						if len(places) == 0 {
							res := recall.Search(st, recall.Query{
								Text:  cue,
								Limit: recall.MostLimit,
								Today: today,
							})
							matched = recallResultHitsAny(res, targetIDs)
						} else {
							for _, place := range places {
								combined := strings.TrimSpace(place + " " + cue)
								if combined == "" || combined == place {
									continue
								}
								res := recall.Search(st, recall.Query{
									Text:  combined,
									Limit: recall.MostLimit,
									Today: today,
								})
								if recallResultHitsAny(res, targetIDs) {
									matched = true
									break
								}
							}
						}
					}
				}
			} else {
				cue := probeYieldedTopicCue(id, backing, src)
				if cue == "" {
					cue = id
				}
				res := recall.Search(st, recall.Query{
					Text:  cue,
					Limit: recall.MostLimit,
					Today: today,
				})
				matched = recallResultHitsAny(res, targetIDs)
			}
			if matched {
				out.Hit++
			} else {
				out.MissedIDs = append(out.MissedIDs, id)
			}
		}
	}
	sort.Strings(out.MissedIDs)
	return out
}

func TestProbeYieldedRecall_IndexedParity(t *testing.T) {
	// The recall ranking this parity check repeats classifies entries with regexps, which the race detector slows past
	// the test step's -timeout=20m (well over 10 minutes for this test alone); scripts/ci.sh's limits step runs it
	// without -race instead.
	if raceEnabled {
		t.Skip("race detector on: checked by scripts/ci.sh's limits step without -race")
	}
	const today = "2026-12-12"
	st := &store.State{
		Entries:    make(map[string]*entry.Entry, 520),
		ActiveDays: []string{"2026-12-10", "2026-12-11", today},
		Exits: &entry.Exits{
			Projects: []entry.KBProject{
				{ID: "proj-orchard", Name: "Orchard"},
				{ID: "proj-foundry", Name: "Foundry"},
				{ID: "proj-harbor", Name: "Harbor"},
			},
		},
		Graph: &store.Graph{
			Nodes: map[string]*store.Node{
				"n-orchard": {ID: "n-orchard", Name: "Orchard", Type: "project", Status: "active", Aliases: []store.Alias{{Name: "果园项目"}}},
				"n-foundry": {ID: "n-foundry", Name: "Foundry", Type: "project", Status: "active"},
				"n-harbor":  {ID: "n-harbor", Name: "Harbor", Type: "project", Status: "active"},
			},
		},
	}

	projects := []string{"proj-orchard", "proj-foundry", "proj-harbor"}
	projNames := []string{"Orchard", "Foundry", "Harbor"}
	topicsZH := []string{"快照校验", "回滚闸门", "分片路由", "冷层压缩", "构建缓存", "索引重建"}
	topicsEN := []string{"snapshot-check", "rollback-gate", "shard-route", "cold-compact", "build-cache", "index-rebuild"}
	mainCoord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Cls: string(entry.SessionDirectHuman), Ro: "user"}

	for i := 0; i < 500; i++ {
		id := fmt.Sprintf("pr-e-%04d", i)
		pIdx := i % len(projects)
		projID := projects[pIdx]
		projName := projNames[pIdx]
		zh := topicsZH[i%len(topicsZH)]
		en := topicsEN[(i*3)%len(topicsEN)]

		e := &entry.Entry{
			ID:        id,
			Facet:     entry.Workflow,
			Kind:      entry.KindRule,
			Status:    entry.Stable,
			Origin:    entry.SelfReport,
			Object:    projName,
			Subject:   projName,
			Count:     2 + (i % 4),
			First:     "2026-11-01",
			Last:      today,
			Situation: fmt.Sprintf("在 %s 处理 %s", projName, zh),
			Choice:    fmt.Sprintf("先验证 %s 再切换 %s", en, zh),
			Text:      fmt.Sprintf("%s 模块必须先执行 %s (%s) 批次 %03d", projName, zh, en, i),
			Evidence: []entry.Evidence{{
				Source: entry.SrcAssistant,
				Ref:    "chats/" + id,
				Day:    today,
				Who:    entry.WhoSelf,
				Role:   "user",
				Quote:  fmt.Sprintf("%s %s", projName, zh),
			}},
		}
		if i < 15 {
			coord := entry.ClaimCoord{S: entry.SrcAssistant, RK: "chats", Ws: projID, Cls: string(entry.SessionCodingAgent), Ro: "user"}
			e.Claims = buildRootApplicabilityClaims(t, e,
				entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: projID}}, Ss: entry.ClaimStated, D: true},
				coord, today)
		} else if i < 30 {
			e.Claims = buildRootApplicabilityClaims(t, e,
				entry.ClaimKey{Ss: entry.ClaimStated, D: true},
				mainCoord, today)
			if i%5 == 0 {
				// Short token entry.
				e.Text = fmt.Sprintf("闸 %s %03d", zh, i)
			}
		}
		st.Entries[id] = e
	}

	led := &ledger.State{
		Rules: map[string]*ledger.LedgerRule{},
	}
	var tier1IDs []string
	var tier2IDs []string
	for i := 0; i < 15; i++ {
		if i%3 == 0 {
			lid := fmt.Sprintf("lr-yield-t1-%02d", i)
			eid := fmt.Sprintf("pr-e-%04d", i)
			led.Rules[lid] = &ledger.LedgerRule{
				ID:             lid,
				Kind:           ledger.KindRule,
				Scope:          "project:" + projects[i%len(projects)],
				Text:           st.Entries[eid].Text,
				Status:         ledger.StatusActive,
				EvidenceIDs:    []string{eid},
				LastEvidenceAt: today,
			}
			tier1IDs = append(tier1IDs, lid)
		} else {
			tier1IDs = append(tier1IDs, fmt.Sprintf("pr-e-%04d", i))
		}
	}
	for i := 15; i < 30; i++ {
		tier2IDs = append(tier2IDs, fmt.Sprintf("pr-e-%04d", i))
	}

	ys := &memsrc.StandingYieldStats{
		PrimarilyElsewhere: len(tier1IDs),
		NoEvidenceHere:     len(tier2IDs),
		YieldedIDsByTier: map[string][]string{
			memsrc.YieldTierPrimarilyElsewhere: tier1IDs,
			memsrc.YieldTierNoEvidenceHere:     tier2IDs,
		},
	}
	src := offlineExitSources{Ledger: led}
	claimsIn := buildSharedClaimsInputFromLog(st, curate.ClaimsReadOn, nil, []string{"main"}, nil)

	want := refProbeYieldedRecallDirect(st, src, claimsIn, today, ys)
	got := probeYieldedRecall(st, src, claimsIn, today, ys)

	if got.Probed != 30 || got.Probed != want.Probed || got.Hit != want.Hit || !slices.Equal(got.MissedIDs, want.MissedIDs) {
		t.Fatalf("probeYieldedRecall mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
	if got.Hit == 0 {
		t.Fatalf("expected non-zero recall hits in parity fixture, got %+v", got)
	}
}

func TestExitAudit_SharedReadAndLookupCacheParity(t *testing.T) {
	// The recall ranking this parity check repeats classifies entries with regexps, which the race detector slows past
	// the test step's -timeout=20m (well over 10 minutes for this test alone); scripts/ci.sh's limits step runs it
	// without -race instead.
	if raceEnabled {
		t.Skip("race detector on: checked by scripts/ci.sh's limits step without -race")
	}
	t.Setenv("ENKEEP_COLD_TIER", "on")
	memsrc.ClearPagePoolCache()
	const asOf = "2026-12-09"

	dir := buildLargeApplicabilityAuditFixture(t)
	stFile, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stFile.Lock()
	// Add dormant cold members linked from a hot Class entry so Retier produces
	// a real cold store exercised across exit-audit phases.
	for i := 0; i < 10; i++ {
		cid := fmt.Sprintf("ea-cold-mem-%02d", i)
		stFile.S.Entries[cid] = &entry.Entry{
			ID:     cid,
			Facet:  entry.Workflow,
			Kind:   entry.KindRule,
			Grain:  entry.Action,
			Status: entry.Dormant,
			Origin: entry.Behavior,
			Text:   fmt.Sprintf("Cold audit fixture member %02d", i),
			First:  "2026-07-01",
			Last:   "2026-07-05",
			Count:  1,
		}
	}
	stFile.S.Entries["ea-hot-class"] = &entry.Entry{
		ID:      "ea-hot-class",
		Facet:   entry.Workflow,
		Kind:    entry.KindRule,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.SelfReport,
		Text:    "Verify cold-backed audit fixture group before deployment",
		First:   "2026-11-01",
		Last:    asOf,
		Count:   3,
		Members: []string{"ea-cold-mem-00", "ea-cold-mem-01", "ea-cold-mem-02"},
	}
	if err := stFile.Save(); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	if err := stFile.Retier(asOf); err != nil {
		stFile.Unlock()
		t.Fatal(err)
	}
	stFile.Unlock()
	if err := stFile.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if !reopened.S.HasColdStore() {
		t.Fatal("expected cold store to be present after Retier")
	}

	var coldScans atomic.Int64
	reopened.S.ColdScanHook = func() { coldScans.Add(1) }

	for _, mode := range []string{curate.ClaimsReadOn, curate.ClaimsReadShadow} {
		opts := exitAuditOpts{
			State:              dir,
			ClaimsRead:         mode,
			Today:              asOf,
			Lang:               "zh-Hans",
			List:               memsrc.StandingProfileApplicability,
			WireHubCaps:        exitAuditDefaultWireHubCaps,
			ProbeYieldedRecall: true,
		}
		memsrc.ClearPagePoolCache()
		coldScans.Store(0)
		rep, probe, err := runExitAuditWithLoadedState(opts, reopened.S, dir, true)
		if err != nil {
			t.Fatalf("runExitAuditWithLoadedState(%s, cached) error: %v", mode, err)
		}
		if scans := coldScans.Load(); scans > 2 {
			t.Fatalf("mode=%s shared-cache exit-audit triggered %d cold scans, want <= 2", mode, scans)
		}

		// Compare field-by-field against uncached execution on the exact same state.
		memsrc.ClearPagePoolCache()
		wantRep, wantProbe, err := runExitAuditWithLoadedState(opts, reopened.S, dir, false)
		if err != nil {
			t.Fatalf("runExitAuditWithLoadedState(%s, uncached) error: %v", mode, err)
		}
		gotJSON, err := json.Marshal(rep)
		if err != nil {
			t.Fatalf("marshal cached report: %v", err)
		}
		wantJSON, err := json.Marshal(wantRep)
		if err != nil {
			t.Fatalf("marshal uncached report: %v", err)
		}
		if string(gotJSON) != string(wantJSON) {
			t.Fatalf("mode=%s cached vs uncached exit-audit report mismatch:\ngot:  %s\nwant: %s", mode, gotJSON, wantJSON)
		}
		if (probe == nil) != (wantProbe == nil) {
			t.Fatalf("mode=%s probe nil mismatch: got=%v want=%v", mode, probe, wantProbe)
		}
		if probe != nil && (probe.Probed != wantProbe.Probed || probe.Hit != wantProbe.Hit || !slices.Equal(probe.MissedIDs, wantProbe.MissedIDs)) {
			t.Fatalf("mode=%s probe mismatch: got=%+v want=%+v", mode, probe, wantProbe)
		}

		// Also verify public runExitAuditWithProbe entrypoint succeeds and reports expected fields.
		pubRep, pubProbe, err := runExitAuditWithProbe(opts)
		if err != nil {
			t.Fatalf("runExitAuditWithProbe(%s) error: %v", mode, err)
		}
		if pubRep == nil || pubRep.ClaimsAudit == nil {
			t.Fatalf("runExitAuditWithProbe(%s) returned nil report or ClaimsAudit", mode)
		}
		wantStatus := exitaudit.ClaimsAuditStatusEvaluated
		if mode == curate.ClaimsReadShadow {
			wantStatus = exitaudit.ClaimsAuditStatusNotApplicable
		}
		if pubRep.ClaimsAudit.Status != wantStatus {
			t.Fatalf("mode=%s ClaimsAudit.Status=%q, want %q", mode, pubRep.ClaimsAudit.Status, wantStatus)
		}
		if pubRep.ClaimsAudit.TotalLiveEntries == 0 {
			t.Fatalf("mode=%s expected non-zero TotalLiveEntries", mode)
		}
		if pubRep.WireAudit == nil || pubRep.WireAssumptions == nil {
			t.Fatalf("mode=%s expected non-nil WireAudit and WireAssumptions", mode)
		}
		if pubProbe == nil {
			t.Fatalf("mode=%s expected non-nil yielded recall probe", mode)
		}
	}
}

func TestCollectStandingEntriesWithProfile_Parity(t *testing.T) {
	memsrc.ClearPagePoolCache()
	const asOf = "2026-12-09"
	dir := buildLargeApplicabilityAuditFixture(t)
	st, err := readState(dir + "/state.json")
	if err != nil {
		t.Fatal(err)
	}
	src, err := loadOfflineExitSources(dir)
	if err != nil {
		t.Fatal(err)
	}
	claimsIn := buildSharedClaimsInput(st, dir, curate.ClaimsReadOn, nil, nil, false)
	for _, profMode := range []string{memsrc.StandingProfileLegacy, memsrc.StandingProfileCore15, memsrc.StandingProfileApplicability} {
		isApp := profMode == memsrc.StandingProfileApplicability
		extras := offlineExitExtrasWithOptions(st, src, nil, asOf, ledger.DefaultPolicy(), isApp, isApp, claimsIn)
		room := 4096
		if isApp {
			room = memsrc.ApplicabilityMaxResidentBytes
		} else if profMode == memsrc.StandingProfileCore15 {
			room = memsrc.Core15TotalBudgetBytes
		}
		got, err := collectStandingEntriesWithProfile(st, nil, extras, room, profMode, asOf, claimsIn)
		if err != nil {
			t.Fatalf("collectStandingEntriesWithProfile(%s) error: %v", profMode, err)
		}
		pageRes, _, err := memsrc.PageWith(st, nil, extras, memsrc.Params{
			Contribution:      memorySourceID,
			Limit:             memsrc.MaxLimit,
			ResidentBytes:     room,
			AsOfDay:           asOf,
			StandingProfile:   profMode,
			UnifiedLine:       isApp,
			ClaimsSource:      claimsIn.Source,
			WireApplicability: isApp,
			WireSource:        claimsIn.Source,
			WireBase: memsrc.WireReadingBase{
				KnownProjects:    claimsIn.Base.KnownProjects,
				KnownProjectSet:  claimsIn.Base.KnownProjectSet,
				MainSpaceNames:   claimsIn.Base.MainSpaceNames,
				MainSpaceNameSet: claimsIn.Base.MainSpaceNameSet,
				TodoClosed:       claimsIn.Base.TodoClosed,
			},
		})
		if err != nil {
			t.Fatalf("PageWith(%s) error: %v", profMode, err)
		}
		var want []memsrc.Entry
		for _, e := range pageRes.Entries {
			if e.Standing {
				want = append(want, e)
			}
		}
		if len(got) != len(want) {
			t.Fatalf("profile=%s standing count mismatch: got=%d want=%d", profMode, len(got), len(want))
		}
		for i := range want {
			if got[i].ID != want[i].ID || got[i].Text != want[i].Text || got[i].Rank != want[i].Rank || !slices.Equal(got[i].Subjects, want[i].Subjects) {
				t.Fatalf("profile=%s standing[%d] mismatch:\ngot:  %+v\nwant: %+v", profMode, i, got[i], want[i])
			}
		}
	}
}

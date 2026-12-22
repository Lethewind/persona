package settle

import (
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func withClaimPerfCounters(t *testing.T) (counting, selfCheck *atomic.Int64) {
	t.Helper()
	var cCount, sCount atomic.Int64
	prevC := claimCountingCounter.Swap(&cCount)
	prevS := claimsSelfCheckFullCounter.Swap(&sCount)
	t.Cleanup(func() {
		claimCountingCounter.Store(prevC)
		claimsSelfCheckFullCounter.Store(prevS)
	})
	return &cCount, &sCount
}

func foldWithFullSelfCheckReference(r ClaimsReading, corrections []ClaimsCorrection, now string, hubReincluded bool) WireApplicability {
	return FoldForWireWithFullSelfCheck(r, corrections, now, hubReincluded)
}

func TestFoldForWire_FastPathZeroSessionEnum(t *testing.T) {
	counting, selfCheck := withClaimPerfCounters(t)

	trivialCases := []struct {
		name string
		r    ClaimsReading
	}{
		{
			name: "single unstated project origin",
			r: readOne(t, buildClaims(t, obsSpec{
				key:  entry.ClaimKey{Ss: entry.ClaimStated},
				unit: "chats/synth-fp-1",
				day:  "2026-12-01",
				rows: []entry.ClaimCoord{wsRow("project-build")},
			}), ClaimsContext{ID: "synth-fp-1", KnownProjects: []string{"project-build"}}),
		},
		{
			name: "single direct limited project",
			r: readOne(t, buildClaims(t, obsSpec{
				key:  entry.ClaimKey{Sc: scProject("project-deploy"), Ss: entry.ClaimStated, D: true},
				unit: "chats/synth-fp-2",
				day:  "2026-12-01",
				rows: []entry.ClaimCoord{wsRow("project-deploy")},
			}), ClaimsContext{ID: "synth-fp-2", KnownProjects: []string{"project-deploy"}}),
		},
		{
			name: "single direct unlimited global",
			r: readOne(t, buildClaims(t, obsSpec{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
				unit: "chats/synth-fp-3",
				day:  "2026-12-01",
				rows: []entry.ClaimCoord{mainRow()},
			}), ClaimsContext{ID: "synth-fp-3"}),
		},
		{
			name: "single direct unlimited lifetime",
			r: readOne(t, buildClaims(t, obsSpec{
				key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{Lt: true}},
				unit: "chats/synth-fp-4",
				day:  "2026-12-01",
				rows: []entry.ClaimCoord{mainRow()},
			}), ClaimsContext{ID: "synth-fp-4"}),
		},
		{
			name: "single actor-limited group",
			r: readOne(t, buildClaims(t, obsSpec{
				key:  entry.ClaimKey{Sc: scProject("project-build"), Ss: entry.ClaimStated, D: true, To: []string{string(ActorWorker)}},
				unit: "agents/synth-fp-5",
				day:  "2026-12-01",
				rows: []entry.ClaimCoord{agentRow("project-build")},
			}), ClaimsContext{ID: "synth-fp-5", KnownProjects: []string{"project-build"}}),
		},
	}

	for _, tc := range trivialCases {
		t.Run(tc.name, func(t *testing.T) {
			counting.Store(0)
			selfCheck.Store(0)

			got := FoldForWire(tc.r, nil, now15, true)
			if n := counting.Load(); n != 0 {
				t.Fatalf("FoldForWire claimCounting calls = %d, want 0", n)
			}
			if n := selfCheck.Load(); n != 0 {
				t.Fatalf("FoldForWire full self-check calls = %d, want 0", n)
			}

			counting.Store(0)
			reasons := ReadingUserPartialExclusionReasons(tc.r, nil, now15)
			if len(reasons) != 0 {
				t.Fatalf("ReadingUserPartialExclusionReasons = %v, want empty", reasons)
			}
			if n := counting.Load(); n != 0 {
				t.Fatalf("ReadingUserPartialExclusionReasons claimCounting calls = %d, want 0", n)
			}

			// Verify 100% field-by-field parity with full claimsFoldSelfCheck.
			ref := foldWithFullSelfCheckReference(tc.r, nil, now15, true)
			if !reflect.DeepEqual(got, ref) {
				t.Fatalf("fast-path fold diverged from full self-check:\ngot: %+v\nref: %+v", got, ref)
			}
		})
	}

	// Multi-group reading without TriLimited time: foldWhen and
	// ReadingUserPartialExclusionReasons must still run zero session scans,
	// while FoldForWire runs full claimsFoldSelfCheck for multi-group parity.
	multi := readOne(t, buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-build"), Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-fp-m1",
			day:  "2026-12-01",
			rows: []entry.ClaimCoord{wsRow("project-build")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-deploy"), Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-fp-m2",
			day:  "2026-12-02",
			rows: []entry.ClaimCoord{wsRow("project-deploy")},
		},
	), ClaimsContext{ID: "synth-fp-multi", KnownProjects: []string{"project-build", "project-deploy"}})

	counting.Store(0)
	var whenOnly WireApplicability
	foldWhen(&whenOnly, claimLiveGroups(multi), nil, now15)
	if n := counting.Load(); n != 0 {
		t.Fatalf("multi-group foldWhen without TriLimited claimCounting = %d, want 0", n)
	}
	if whenOnly.When.Mode != WireModeUnstated {
		t.Fatalf("multi-group foldWhen mode = %q, want %q", whenOnly.When.Mode, WireModeUnstated)
	}

	counting.Store(0)
	if rs := ReadingUserPartialExclusionReasons(multi, nil, now15); len(rs) != 0 {
		t.Fatalf("multi-group ReadingUserPartialExclusionReasons = %v, want empty", rs)
	}
	if n := counting.Load(); n != 0 {
		t.Fatalf("multi-group ReadingUserPartialExclusionReasons claimCounting = %d, want 0", n)
	}

	selfCheck.Store(0)
	wMulti := FoldForWire(multi, nil, now15, true)
	if n := selfCheck.Load(); n != 0 {
		t.Fatalf("online multi-group FoldForWire full self-check calls = %d, want 0", n)
	}
	if len(wMulti.Violations) != 0 {
		t.Fatalf("multi-group FoldForWire violations = %v, want empty", wMulti.Violations)
	}
	selfCheck.Store(0)
	wMultiRef := FoldForWireWithFullSelfCheck(multi, nil, now15, true)
	if n := selfCheck.Load(); n == 0 {
		t.Fatal("FoldForWireWithFullSelfCheck must run full claimsFoldSelfCheck")
	}
	if !reflect.DeepEqual(wMulti, wMultiRef) {
		t.Fatalf("multi-group online FoldForWire diverged from FoldForWireWithFullSelfCheck:\ngot: %+v\nref: %+v", wMulti, wMultiRef)
	}

	// Complex single-group cases stay off the full session matrix online while
	// matching FoldForWireWithFullSelfCheck field-for-field.
	t.Run("complex cases skip full self-check online with exact parity", func(t *testing.T) {
		// 1. User place exclusion correction.
		exclPlace := Place{System: SystemPersona, Project: "project-staging"}
		corrs := []ClaimsCorrection{{
			Event: ApplicabilityCorrection{
				ID:    "corr-fp-1",
				At:    "2026-12-02T00:00:00Z",
				Type:  ApplicabilityNotHere,
				Place: &exclPlace,
			},
		}}
		rExcl := readOne(t, buildClaims(t, obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-fp-c1",
			day:  "2026-12-01",
			rows: []entry.ClaimCoord{mainRow()},
		}), ClaimsContext{ID: "synth-fp-c1", Corrections: corrs})
		selfCheck.Store(0)
		wExcl := FoldForWire(rExcl, corrs, now15, true)
		if selfCheck.Load() != 0 {
			t.Fatal("online FoldForWire with non-reincluded correction must not run full self-check")
		}
		if len(wExcl.Violations) != 0 {
			t.Fatalf("correction fold violations = %v", wExcl.Violations)
		}
		selfCheck.Store(0)
		wExclRef := FoldForWireWithFullSelfCheck(rExcl, corrs, now15, true)
		if selfCheck.Load() == 0 {
			t.Fatal("FoldForWireWithFullSelfCheck with correction must run full self-check")
		}
		if !reflect.DeepEqual(wExcl, wExclRef) {
			t.Fatalf("correction fold diverged:\ngot: %+v\nref: %+v", wExcl, wExclRef)
		}

		// 2. Space + project multi-coordinate origin must still report cite_node_without_space.
		rSpaceProj := readOne(t, buildClaims(t, obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated},
			unit: "chats/synth-fp-c2",
			day:  "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Sp: "space-ops", Ws: "project-build", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
		}), ClaimsContext{ID: "synth-fp-c2", KnownProjects: []string{"project-build"}})
		selfCheck.Store(0)
		wSP := FoldForWire(rSpaceProj, nil, now15, true)
		if selfCheck.Load() != 0 {
			t.Fatal("online space+project origin must not run full self-check")
		}
		if !hasReason(wSP.Inexact, FoldInexactCiteNodeWithoutSpace) {
			t.Fatalf("space+project origin inexact = %v, want %s", wSP.Inexact, FoldInexactCiteNodeWithoutSpace)
		}
		if ref := FoldForWireWithFullSelfCheck(rSpaceProj, nil, now15, true); !reflect.DeepEqual(wSP, ref) {
			t.Fatalf("space+project origin diverged:\ngot: %+v\nref: %+v", wSP, ref)
		}

		// 3. External system origin must keep external_system_widened_inside without full self-check.
		rExt := readOne(t, buildClaims(t, obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated},
			unit: "threads/synth-fp-c3",
			day:  "2026-12-01",
			rows: []entry.ClaimCoord{{S: "legacy-tracker", Ws: "project-build"}},
		}), ClaimsContext{ID: "synth-fp-c3"})
		selfCheck.Store(0)
		wExt := FoldForWire(rExt, nil, now15, true)
		if selfCheck.Load() != 0 {
			t.Fatal("online external system origin must not run full self-check")
		}
		if !hasReason(wExt.Inexact, FoldInexactExternalInner) {
			t.Fatalf("external system origin inexact = %v, want %s", wExt.Inexact, FoldInexactExternalInner)
		}
		if ref := FoldForWireWithFullSelfCheck(rExt, nil, now15, true); !reflect.DeepEqual(wExt, ref) {
			t.Fatalf("external system origin diverged:\ngot: %+v\nref: %+v", wExt, ref)
		}

		// 4. Limited time window must keep exact window without full self-check.
		// Use a start date strictly after the sighting day so ClaimKey normalization preserves F.
		rTimed := readOne(t, buildClaims(t, obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{F: "2026-12-05", U: "2026-12-31"}},
			unit: "chats/synth-fp-c4",
			day:  "2026-12-01",
			rows: []entry.ClaimCoord{mainRow()},
		}), ClaimsContext{ID: "synth-fp-c4"})
		selfCheck.Store(0)
		wTimed := FoldForWire(rTimed, nil, now15, true)
		if selfCheck.Load() != 0 {
			t.Fatal("online TriLimited group must not run full self-check")
		}
		if wTimed.When.Mode != WireModeLimited || wTimed.When.Start != "2026-12-05" || wTimed.When.End == nil || wTimed.When.End.Date != "2026-12-31" {
			t.Fatalf("TriLimited fold when = %+v", wTimed.When)
		}
		if ref := FoldForWireWithFullSelfCheck(rTimed, nil, now15, true); !reflect.DeepEqual(wTimed, ref) {
			t.Fatalf("TriLimited fold diverged:\ngot: %+v\nref: %+v", wTimed, ref)
		}
	})
}

// buildContractMembersUnmemoizedRef is an independent un-memoized depth-6
// reference builder used only for exact parity checks in DAG tests.
func buildContractMembersUnmemoizedRef(
	tops []*entry.Entry,
	lookup func(string) *entry.Entry,
	corrections func(string) []ClaimsCorrection,
) []ClaimsMember {
	pathVisited := map[string]bool{}
	var walk func(e *entry.Entry, depth int) (ClaimsMember, bool)
	walk = func(e *entry.Entry, depth int) (ClaimsMember, bool) {
		if e == nil || !e.Live() {
			return ClaimsMember{}, false
		}
		if pathVisited[e.ID] {
			return ClaimsMember{}, false
		}
		pathVisited[e.ID] = true
		defer delete(pathVisited, e.ID)
		var mc []ClaimsCorrection
		if corrections != nil {
			mc = corrections(e.ID)
		}
		m := ClaimsMember{ID: e.ID, Corrections: mc}
		if !EntryIsMemberContainer(e) {
			m.Entry = e
			m.Born = entry.ClaimBirthChannel(e)
			m.Claims = e.Claims
			return m, true
		}
		if depth < claimsMemberMaxDepth && lookup != nil {
			seen := map[string]bool{e.ID: true}
			for _, sid := range e.Members {
				if sid == "" || seen[sid] {
					continue
				}
				seen[sid] = true
				if se := lookup(sid); se != nil {
					if child, ok := walk(se, depth+1); ok {
						m.Members = append(m.Members, child)
					}
				}
			}
		}
		return m, true
	}
	var out []ClaimsMember
	for _, e := range tops {
		if m, ok := walk(e, 1); ok {
			out = append(out, m)
		}
	}
	return out
}

func readClaimsMembersUnmemoizedRef(members []ClaimsMember, ctx ClaimsContext) ClaimsReading {
	ensureClaimsContextSets(&ctx)
	r := ClaimsReading{ID: ctx.ID, supersede: ClaimsSupersession}
	entryOwn := claimResolve(ctx.Corrections)
	visited := map[string]bool{}
	seenDropped := map[string]bool{}
	var walk func(ms []ClaimsMember, inherited []ClaimsCorrection, depth int)
	walk = func(ms []ClaimsMember, inherited []ClaimsCorrection, depth int) {
		if depth > claimsMemberMaxDepth {
			return
		}
		for _, m := range ms {
			if m.Dead || (m.Entry != nil && !m.Entry.Live()) {
				continue
			}
			if m.ID != "" {
				if visited[m.ID] {
					continue
				}
				visited[m.ID] = true
			}
			kept, dropped := memberExclusions(m.Corrections)
			for _, d := range dropped {
				if !seenDropped[d] {
					seenDropped[d] = true
					r.MemberWidensDropped = append(r.MemberWidensDropped, d)
				}
			}
			own := mergeCorrectionsByAt(kept, inherited)
			mctx := ctx
			mctx.Corrections = mergeCorrectionsByAt(own, entryOwn)
			if m.Entry != nil {
				mctx.Seed = m.Entry.Seed
				mctx.PersonFact = entryPersonFact(m.Entry)
			}
			baseCtx := mctx
			baseCtx.Corrections = entryOwn
			for _, g := range readMember(m, mctx, r.supersede) {
				r.Groups = append(r.Groups, memberWidenWithinRange(g, baseCtx, own))
			}
			if len(m.Members) > 0 {
				walk(m.Members, own, depth+1)
			}
			if m.ID != "" {
				delete(visited, m.ID)
			}
		}
	}
	walk(members, nil, 1)
	return r
}

func TestBuildContractMembers_DiamondDAGMemoized(t *testing.T) {
	// Construct a depth-6 diamond DAG with 2^5 = 32 root-to-leaf paths over
	// 11 shared nodes, plus two top-level parent containers sharing the same
	// diamond (13 distinct nodes total).
	entries := map[string]*entry.Entry{}

	makeLeaf := func(id, project, unit string) *entry.Entry {
		ev := []entry.Evidence{{
			Source: "S1", Ref: unit, Day: "2026-12-01",
			Workspace: project, Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}}
		c := buildClaims(t, obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
			unit: unit,
			day:  "2026-12-01",
			rows: []entry.ClaimCoord{{S: "S1", Ws: project, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		})
		c.SetSeen(ev)
		return &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Stable, Origin: entry.Behavior,
			Text:     "Verify container image digest before deployment in " + project,
			Evidence: ev, Claims: c,
		}
	}

	leafA := makeLeaf("dag-l6-a", "project-build", "chats/synth-dag-a")
	leafB := makeLeaf("dag-l6-b", "project-deploy", "chats/synth-dag-b")
	entries[leafA.ID] = leafA
	entries[leafB.ID] = leafB

	nextMembers := []string{leafA.ID, leafB.ID}
	for layer := 5; layer >= 2; layer-- {
		idA := fmt.Sprintf("dag-l%d-a", layer)
		idB := fmt.Sprintf("dag-l%d-b", layer)
		entries[idA] = &entry.Entry{
			ID: idA, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
			Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic container " + idA,
			Members: append([]string(nil), nextMembers...),
		}
		entries[idB] = &entry.Entry{
			ID: idB, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
			Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic container " + idB,
			Members: append([]string(nil), nextMembers...),
		}
		nextMembers = []string{idA, idB}
	}

	root := &entry.Entry{
		ID: "dag-l1-root", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Abstract,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic abstract root",
		Members: append([]string(nil), nextMembers...),
	}
	entries[root.ID] = root

	// 1. Single-root depth-6 diamond (32 paths): lookup and corrections stay O(V),
	// and ReadClaimsMembers produces deduplicated r.Groups with zero duplicates.
	var lookupCalls, corrCalls int
	lookup := func(id string) *entry.Entry {
		lookupCalls++
		return entries[id]
	}
	corrFn := func(id string) []ClaimsCorrection {
		corrCalls++
		return nil
	}

	members := BuildContractMembers([]*entry.Entry{root}, lookup, corrFn, entry.ClaimBirthChannel, true)
	const nodeCount = 11
	if lookupCalls > nodeCount {
		t.Fatalf("diamond DAG lookup calls = %d, want <= %d (O(V), not exponential)", lookupCalls, nodeCount)
	}
	if corrCalls > nodeCount {
		t.Fatalf("diamond DAG corrections calls = %d, want <= %d (O(V))", corrCalls, nodeCount)
	}

	ctx := ClaimsContext{ID: root.ID, KnownProjects: []string{"project-build", "project-deploy"}}
	reading := ReadClaimsMembers(members, ctx)
	if len(reading.Groups) != 2 {
		t.Fatalf("deduplicated r.Groups len = %d, want 2 (no duplicate groups from 32 paths)", len(reading.Groups))
	}

	// Verify exact parity against un-memoized reference across probe sessions and FoldForWire.
	refMembers := buildContractMembersUnmemoizedRef([]*entry.Entry{root}, func(id string) *entry.Entry { return entries[id] }, nil)
	refReading := readClaimsMembersUnmemoizedRef(refMembers, ctx)
	if len(refReading.Groups) != 32 {
		t.Fatalf("reference un-memoized groups = %d, want 32 (confirming diamond multiplicity)", len(refReading.Groups))
	}
	probes := []SessionFacts{
		sessMain(now15),
		sessProject("project-build", now15),
		sessProject("project-deploy", now15),
		sessProject("project-other", now15),
	}
	for _, f := range probes {
		if got, want := MatchClaims(reading, f), MatchClaims(refReading, f); !reflect.DeepEqual(got, want) {
			t.Fatalf("MatchClaims parity failed at %+v:\ngot:  %+v\nwant: %+v", f, got, want)
		}
	}
	if gotW, wantW := FoldForWire(reading, nil, now15, true), FoldForWire(refReading, nil, now15, true); !reflect.DeepEqual(gotW, wantW) {
		t.Fatalf("FoldForWire parity failed:\ngot:  %+v\nwant: %+v", gotW, wantW)
	}

	// 2. Two parent containers sharing the same diamond (13 distinct nodes total):
	// parentA carries a user exclusion on project-build while parentB carries none.
	// Memoization must isolate inherited exclusions so parentB still matches
	// project-build while parentA excludes it, matching the un-memoized reference.
	parentA := &entry.Entry{
		ID: "dag-parent-a", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Abstract,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic parent A",
		Members: []string{"dag-l3-a", "dag-l3-b"},
	}
	parentB := &entry.Entry{
		ID: "dag-parent-b", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Abstract,
		Status: entry.Stable, Origin: entry.Behavior, Text: "Synthetic parent B",
		Members: []string{"dag-l3-a", "dag-l3-b"},
	}
	entries[parentA.ID] = parentA
	entries[parentB.ID] = parentB

	exclBuild := Place{System: SystemPersona, Project: "project-build"}
	parentCorr := func(id string) []ClaimsCorrection {
		if id == parentA.ID {
			return []ClaimsCorrection{{
				Event: ApplicabilityCorrection{
					ID:    "corr-dag-parent-a",
					At:    "2026-12-02T00:00:00Z",
					Type:  ApplicabilityNotHere,
					Place: &exclBuild,
				},
			}}
		}
		return nil
	}

	lookupCalls = 0
	sharedMembers := BuildContractMembers([]*entry.Entry{parentA, parentB}, lookup, parentCorr, entry.ClaimBirthChannel, true)
	if lookupCalls > len(entries) {
		t.Fatalf("shared-parent diamond lookup calls = %d, want <= %d", lookupCalls, len(entries))
	}

	sharedCtx := ClaimsContext{ID: "dag-shared-line", KnownProjects: []string{"project-build", "project-deploy"}}
	gotShared := ReadClaimsMembers(sharedMembers, sharedCtx)
	refSharedMembers := buildContractMembersUnmemoizedRef([]*entry.Entry{parentA, parentB}, func(id string) *entry.Entry { return entries[id] }, parentCorr)
	refShared := readClaimsMembersUnmemoizedRef(refSharedMembers, sharedCtx)

	// Under parentA alone, project-build is excluded; under both parentA + parentB,
	// parentB's unexcluded branch keeps project-build shown, matching the reference.
	onlyAMembers := BuildContractMembers([]*entry.Entry{parentA}, func(id string) *entry.Entry { return entries[id] }, parentCorr, entry.ClaimBirthChannel, true)
	onlyAReading := ReadClaimsMembers(onlyAMembers, ClaimsContext{ID: parentA.ID, KnownProjects: []string{"project-build", "project-deploy"}})
	if m := MatchClaims(onlyAReading, sessProject("project-build", now15)); m.Shown {
		t.Fatalf("parentA alone should hide project-build via inherited exclusion, got %+v", m)
	}
	if m := MatchClaims(gotShared, sessProject("project-build", now15)); !m.Shown {
		t.Fatalf("parentA + parentB must keep project-build shown via parentB's unexcluded branch, got %+v", m)
	}
	if len(gotShared.Groups) != 4 {
		t.Fatalf("parentA (2 excluded groups) + parentB (2 unexcluded groups) = %d groups, want 4", len(gotShared.Groups))
	}
	for _, f := range probes {
		if got, want := MatchClaims(gotShared, f), MatchClaims(refShared, f); !reflect.DeepEqual(got, want) {
			t.Fatalf("shared-parent MatchClaims parity failed at %+v:\ngot:  %+v\nwant: %+v", f, got, want)
		}
	}
	if gotW, wantW := FoldForWire(gotShared, nil, now15, true), FoldForWire(refShared, nil, now15, true); !reflect.DeepEqual(gotW, wantW) {
		t.Fatalf("shared-parent FoldForWire parity failed:\ngot:  %+v\nwant: %+v", gotW, wantW)
	}
}

func TestReadClaimsMembers_CorrectionsDigestAllCrossDimension(t *testing.T) {
	// Verify ClaimsCorrectionsDigest distinguishes Dimension, DirectUser, and
	// explicit Place presence even when IDs are empty.
	allPlace := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{
			At:        "2026-12-01",
			Type:      ApplicabilityNotHere,
			Dimension: CorrectionDimensionPlace,
			All:       true,
		},
	}}
	allActor := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{
			At:        "2026-12-01",
			Type:      ApplicabilityNotHere,
			Dimension: CorrectionDimensionActor,
			All:       true,
		},
	}}
	if ClaimsCorrectionsDigest(allPlace) == ClaimsCorrectionsDigest(allActor) {
		t.Fatal("ClaimsCorrectionsDigest collided on All:true with different Dimension")
	}

	directTrue := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{
			At:         "2026-12-01",
			Type:       ApplicabilityHereToo,
			Dimension:  CorrectionDimensionPlace,
			All:        true,
			DirectUser: true,
		},
	}}
	directFalse := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{
			At:         "2026-12-01",
			Type:       ApplicabilityHereToo,
			Dimension:  CorrectionDimensionPlace,
			All:        true,
			DirectUser: false,
		},
	}}
	if ClaimsCorrectionsDigest(directTrue) == ClaimsCorrectionsDigest(directFalse) {
		t.Fatal("ClaimsCorrectionsDigest collided on DirectUser true vs false")
	}

	nilPlace := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{At: "2026-12-01", Type: ApplicabilityNotHere, Place: nil},
	}}
	emptyPlace := []ClaimsCorrection{{
		Event: ApplicabilityCorrection{At: "2026-12-01", Type: ApplicabilityNotHere, Place: &Place{}},
	}}
	if ClaimsCorrectionsDigest(nilPlace) == ClaimsCorrectionsDigest(emptyPlace) {
		t.Fatal("ClaimsCorrectionsDigest collided on nil Place vs empty Place{}")
	}

	// Two parent containers sharing one child leaf: parentA excludes all places,
	// parentB excludes all actors, both with empty event IDs. Memoization must
	// not collide and must match the un-memoized reference field-by-field.
	ev := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-crossdim-1", Day: "2026-12-01",
		Workspace: "project-build", Who: entry.WhoSelf, Role: "user",
		SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-crossdim-1",
		day:  "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Ws: "project-build", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	})
	c.SetSeen(ev)
	leaf := &entry.Entry{
		ID: "synth-crossdim-leaf", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Synthetic shared leaf", Evidence: ev, Claims: c,
	}
	childMember := ClaimsMember{ID: leaf.ID, Entry: leaf, Born: entry.ClaimBirthChannel(leaf)}
	members := []ClaimsMember{
		{
			ID:          "synth-crossdim-parent-a",
			Corrections: allPlace,
			Members:     []ClaimsMember{childMember},
		},
		{
			ID:          "synth-crossdim-parent-b",
			Corrections: allActor,
			Members:     []ClaimsMember{childMember},
		},
	}

	ctx := ClaimsContext{ID: "synth-crossdim-root", KnownProjects: []string{"project-build"}}
	got := ReadClaimsMembers(members, ctx)
	ref := readClaimsMembersUnmemoizedRef(members, ctx)
	if !reflect.DeepEqual(got.Groups, ref.Groups) {
		t.Fatalf("cross-dimension All:true memoized groups diverged from un-memoized reference:\ngot:  %+v\nwant: %+v", got.Groups, ref.Groups)
	}
	if len(got.Groups) != 2 {
		t.Fatalf("expected 2 distinct groups (place ExcludeAll + actor ExcludeAll), got %d", len(got.Groups))
	}
	if !got.Groups[0].App.Place.ExcludeAll || got.Groups[0].App.Actor.ExcludeAll {
		t.Fatalf("group 0 unexpected flags: place.ExcludeAll=%v actor.ExcludeAll=%v", got.Groups[0].App.Place.ExcludeAll, got.Groups[0].App.Actor.ExcludeAll)
	}
	if got.Groups[1].App.Place.ExcludeAll || !got.Groups[1].App.Actor.ExcludeAll {
		t.Fatalf("group 1 unexpected flags: place.ExcludeAll=%v actor.ExcludeAll=%v", got.Groups[1].App.Place.ExcludeAll, got.Groups[1].App.Actor.ExcludeAll)
	}
}

func TestReadClaimsMembers_MemoHitPreservesMemberWidensDropped(t *testing.T) {
	ev := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-widen-1", Day: "2026-12-01",
		Workspace: "project-build", Who: entry.WhoSelf, Role: "user",
		SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-widen-1",
		day:  "2026-12-01",
		rows: []entry.ClaimCoord{{S: "S1", Ws: "project-build", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	})
	c.SetSeen(ev)
	leaf := &entry.Entry{
		ID: "synth-widen-leaf", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Synthetic leaf with dropped widens", Evidence: ev, Claims: c,
	}
	excl := Place{System: SystemPersona, Project: "project-build"}
	widenA := Place{System: SystemPersona, Project: "project-other-a"}
	widenB := Place{System: SystemPersona, Project: "project-other-b"}
	exclCorr := ClaimsCorrection{
		Event: ApplicabilityCorrection{
			ID: "excl-shared", At: "2026-12-01T00:00:00Z", Type: ApplicabilityNotHere, Place: &excl,
		},
	}
	// Two direct ClaimsMember entries with the same ID, Entry, and kept exclusion
	// (so the second hits memo[mkey]) but distinct dropped widen events.
	members := []ClaimsMember{
		{
			ID:    leaf.ID,
			Entry: leaf,
			Born:  entry.ClaimBirthChannel(leaf),
			Corrections: []ClaimsCorrection{
				exclCorr,
				{Event: ApplicabilityCorrection{ID: "widen-drop-1", At: "2026-12-02T00:00:00Z", Type: ApplicabilityHereToo, Place: &widenA}},
			},
		},
		{
			ID:    leaf.ID,
			Entry: leaf,
			Born:  entry.ClaimBirthChannel(leaf),
			Corrections: []ClaimsCorrection{
				exclCorr,
				{Event: ApplicabilityCorrection{ID: "widen-drop-2", At: "2026-12-03T00:00:00Z", Type: ApplicabilityHereToo, Place: &widenB}},
			},
		},
	}

	ctx := ClaimsContext{ID: "synth-widen-root", KnownProjects: []string{"project-build"}}
	got := ReadClaimsMembers(members, ctx)
	ref := readClaimsMembersUnmemoizedRef(members, ctx)
	if !reflect.DeepEqual(got.MemberWidensDropped, []string{"widen-drop-1", "widen-drop-2"}) {
		t.Fatalf("MemberWidensDropped = %v, want [widen-drop-1 widen-drop-2]", got.MemberWidensDropped)
	}
	if !reflect.DeepEqual(got.MemberWidensDropped, ref.MemberWidensDropped) {
		t.Fatalf("MemberWidensDropped diverged from un-memoized reference: got %v, want %v", got.MemberWidensDropped, ref.MemberWidensDropped)
	}
}

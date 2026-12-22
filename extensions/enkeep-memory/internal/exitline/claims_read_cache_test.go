package exitline

import (
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
)

func TestClaimsReadCache_IsolatedAndParity(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")

	makeLeaf := func(id, project, unit string) *entry.Entry {
		ev := []entry.Evidence{{
			Source: "S1", Ref: unit, Day: "2026-12-01",
			Workspace: project, Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}}
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: project}}, Ss: entry.ClaimStated, D: true},
			"", "", unit, "2026-12-01", false,
			[]entry.ClaimCoord{{S: "S1", Ws: project, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatal(err)
		}
		c.SetSeen(ev)
		return &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Stable, Origin: entry.Behavior,
			Text: "Synthetic verify build artifacts in " + project, Evidence: ev, Claims: c,
		}
	}

	m1 := makeLeaf("synth-rc-m1", "project-build", "chats/synth-rc-1")
	m2 := makeLeaf("synth-rc-m2", "project-deploy", "chats/synth-rc-2")
	cls := &entry.Entry{
		ID: "synth-rc-cls", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.Behavior,
		Text:    "Synthetic container rule",
		Members: []string{m1.ID, m2.ID},
	}
	byID := map[string]*entry.Entry{m1.ID: m1, m2.ID: m2, cls.ID: cls}

	exclEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-02T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     cls.ID,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-staging"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-rc-u", Day: "2026-12-02", N: 1},
	})
	corrLog := []settle.ApplicabilityLogEvent{exclEv}
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)

	// Uncached baseline.
	var uncachedLookups atomic.Int64
	srcUncached := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { uncachedLookups.Add(1); return byID[id] },
		Corrections:       corrLog,
		CorrectionIndex:   corrIdx,
		CorrectionsLoaded: true,
		KnownProjects:     []string{"project-build", "project-deploy", "project-staging"},
	}
	wantSingle := ReadingFromEntriesResolved(srcUncached, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
	wantCarrier := ReadingFromEntriesResolved(srcUncached, "carrier-synth-1", []*entry.Entry{cls, m1}, settle.ClaimsContext{})
	wantFold := settle.FoldForWire(wantSingle.Reading, wantSingle.Corrections, "2026-12-15", true)

	// Cached pass: identical field-by-field output, container expanded only once.
	var cachedLookups atomic.Int64
	cache := NewClaimsReadCache(0)
	srcCached := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { cachedLookups.Add(1); return byID[id] },
		Corrections:       corrLog,
		CorrectionIndex:   corrIdx,
		CorrectionsLoaded: true,
		KnownProjects:     []string{"project-build", "project-deploy", "project-staging"},
		ReadCache:         cache,
	}

	gotSingle1 := ReadingFromEntriesResolved(srcCached, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
	lookupsAfterFirst := cachedLookups.Load()
	if lookupsAfterFirst == 0 {
		t.Fatal("expected initial container resolution to invoke Lookup")
	}
	for i := 0; i < 5; i++ {
		gotSingleN := ReadingFromEntriesResolved(srcCached, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
		if !reflect.DeepEqual(gotSingleN, wantSingle) {
			t.Fatalf("cached single call %d diverged from uncached baseline", i)
		}
	}
	if cachedLookups.Load() != lookupsAfterFirst {
		t.Fatalf("repeated cached container reads triggered extra lookups: got %d, want %d", cachedLookups.Load(), lookupsAfterFirst)
	}
	if !reflect.DeepEqual(gotSingle1, wantSingle) {
		t.Fatalf("initial cached reading diverged from uncached baseline")
	}

	gotCarrier1 := ReadingFromEntriesResolved(srcCached, "carrier-synth-1", []*entry.Entry{cls, m1}, settle.ClaimsContext{})
	lookupsAfterCarrier := cachedLookups.Load()
	gotCarrier2 := ReadingFromEntriesResolved(srcCached, "carrier-synth-1", []*entry.Entry{cls, m1}, settle.ClaimsContext{})
	if cachedLookups.Load() != lookupsAfterCarrier {
		t.Fatalf("repeated cached carrier reads triggered extra lookups: got %d, want %d", cachedLookups.Load(), lookupsAfterCarrier)
	}
	if !reflect.DeepEqual(gotCarrier1, wantCarrier) || !reflect.DeepEqual(gotCarrier2, wantCarrier) {
		t.Fatalf("cached carrier reading diverged from uncached baseline")
	}

	gotFold1 := FoldForWireCached(srcCached, cls.ID, gotSingle1.Reading, gotSingle1.Corrections, "2026-12-15", true)
	gotFold2 := FoldForWireCached(srcCached, cls.ID, gotSingle1.Reading, gotSingle1.Corrections, "2026-12-15", true)
	if !reflect.DeepEqual(gotFold1, wantFold) || !reflect.DeepEqual(gotFold2, wantFold) {
		t.Fatalf("FoldForWireCached diverged from settle.FoldForWire")
	}
	rLen, fLen := cache.Len()
	if rLen != 2 || fLen != 1 {
		t.Fatalf("cache.Len() = (%d, %d), want (2, 1)", rLen, fLen)
	}

	// Separate pass cache is isolated and Clear drops retained entries.
	otherCache := NewClaimsReadCache(2)
	srcOther := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { return byID[id] },
		CorrectionsLoaded: false,
		ReadCache:         otherCache,
	}
	otherRes := ReadingFromEntriesResolved(srcOther, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
	if otherRes.PerEntryCorrections {
		t.Fatal("isolated cache without CorrectionsLoaded should have PerEntryCorrections=false")
	}
	if !gotSingle1.PerEntryCorrections {
		t.Fatal("first cache reading should retain PerEntryCorrections=true")
	}

	// Capacity bound prevents unbounded growth.
	for i := 0; i < 5; i++ {
		_ = otherCache.FoldForWire(fmt.Sprintf("k-%d", i), gotSingle1.Reading, nil, "2026-12-15", true)
	}
	_, otherFLen := otherCache.Len()
	if otherFLen > 2 {
		t.Fatalf("bounded cache exceeded maxEntries=2: got %d", otherFLen)
	}

	// Concurrency (-race) check on one read-only snapshot cache.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				rr := ReadingFromEntriesResolved(srcCached, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
				w := FoldForWireCached(srcCached, cls.ID, rr.Reading, rr.Corrections, "2026-12-15", true)
				if !reflect.DeepEqual(w, wantFold) {
					t.Errorf("concurrent FoldForWireCached mismatch")
					return
				}
			}
		}()
	}
	wg.Wait()

	cache.Clear()
	if rAfter, fAfter := cache.Len(); rAfter != 0 || fAfter != 0 {
		t.Fatalf("cache.Len() after Clear = (%d, %d), want (0, 0)", rAfter, fAfter)
	}
}

func TestClaimsReadCache_FoldKeyDistinguishesContent(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")

	makeReading := func(id, project string) settle.ClaimsReading {
		ev := []entry.Evidence{{
			Source: "S1", Ref: "chats/synth-fk-" + project, Day: "2026-12-01",
			Workspace: project, Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
		}}
		c := entry.NewClaims()
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: project}}, Ss: entry.ClaimStated, D: true},
			"", "", "chats/synth-fk-"+project, "2026-12-01", false,
			[]entry.ClaimCoord{{S: "S1", Ws: project, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatal(err)
		}
		c.SetSeen(ev)
		e := &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Stable, Origin: entry.Behavior,
			Text: "Synthetic fold key rule for " + project, Evidence: ev, Claims: c,
		}
		return settle.ReadEntryClaims(e, c, entry.ClaimBirthChannel(e), settle.ClaimsContext{
			ID: id, KnownProjects: []string{"project-alpha", "project-beta", "project-gamma"},
		})
	}

	rAlpha := makeReading("synth-fk-1", "project-alpha")
	rBeta := makeReading("synth-fk-1", "project-beta")
	cache := NewClaimsReadCache(0)

	// Same cacheID with two distinct readings having identical len(Groups)==1.
	gotAlpha := cache.FoldForWire("synth-fk-1", rAlpha, nil, "2026-12-15", true)
	gotBeta := cache.FoldForWire("synth-fk-1", rBeta, nil, "2026-12-15", true)
	wantAlpha := settle.FoldForWire(rAlpha, nil, "2026-12-15", true)
	wantBeta := settle.FoldForWire(rBeta, nil, "2026-12-15", true)
	if !reflect.DeepEqual(gotAlpha, wantAlpha) {
		t.Fatalf("rAlpha fold mismatch:\ngot:  %+v\nwant: %+v", gotAlpha, wantAlpha)
	}
	if !reflect.DeepEqual(gotBeta, wantBeta) {
		t.Fatalf("rBeta fold collided with rAlpha:\ngot:  %+v\nwant: %+v", gotBeta, wantBeta)
	}
	if reflect.DeepEqual(gotAlpha, gotBeta) {
		t.Fatal("expected distinct WireApplicability for rAlpha vs rBeta")
	}

	// Same cacheID and same rAlpha with distinct 1-element correction slices.
	corrCases := []struct {
		name  string
		corrs []settle.ClaimsCorrection
	}{
		{
			name: "user_place_beta",
			corrs: []settle.ClaimsCorrection{{
				Event: settle.ApplicabilityCorrection{
					ID: "c1", At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
					Dimension: settle.CorrectionDimensionPlace,
					Place:     &settle.Place{System: settle.SystemPersona, Project: "project-beta"},
				},
			}},
		},
		{
			name: "user_place_gamma",
			corrs: []settle.ClaimsCorrection{{
				Event: settle.ApplicabilityCorrection{
					ID: "c2", At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
					Dimension: settle.CorrectionDimensionPlace,
					Place:     &settle.Place{System: settle.SystemPersona, Project: "project-gamma"},
				},
			}},
		},
		{
			name: "reading_place_beta",
			corrs: []settle.ClaimsCorrection{{
				Reading: true,
				Event: settle.ApplicabilityCorrection{
					ID: "c1", At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
					Dimension: settle.CorrectionDimensionPlace,
					Place:     &settle.Place{System: settle.SystemPersona, Project: "project-beta"},
				},
			}},
		},
		{
			name: "user_all_place",
			corrs: []settle.ClaimsCorrection{{
				Event: settle.ApplicabilityCorrection{
					At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
					Dimension: settle.CorrectionDimensionPlace, All: true,
				},
			}},
		},
		{
			name: "user_all_actor",
			corrs: []settle.ClaimsCorrection{{
				Event: settle.ApplicabilityCorrection{
					At: "2026-12-02T00:00:00Z", Type: settle.ApplicabilityNotHere,
					Dimension: settle.CorrectionDimensionActor, All: true,
				},
			}},
		},
	}

	for _, tc := range corrCases {
		got := cache.FoldForWire("synth-fk-1", rAlpha, tc.corrs, "2026-12-15", true)
		want := settle.FoldForWire(rAlpha, tc.corrs, "2026-12-15", true)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: FoldForWire cache collided or diverged:\ngot:  %+v\nwant: %+v", tc.name, got, want)
		}
	}
}

func TestClaimsReadCache_SourceFieldsAndReturnIsolation(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")

	// 1. src.KnownProjects replacement on the same ClaimsSource must take effect immediately.
	evProj := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-kp-1", Day: "2026-12-01",
		Workspace: "project-other", Who: entry.WhoSelf, Role: "user",
		SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	cProj := entry.NewClaims()
	obsProj, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: "project-alpha"}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-kp-1", "2026-12-01", false,
		[]entry.ClaimCoord{{S: "S1", Ws: "project-other", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cProj.Observe(obsProj); err != nil {
		t.Fatal(err)
	}
	cProj.SetSeen(evProj)
	eProj := &entry.Entry{
		ID: "synth-kp-e1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Synthetic project-scoped rule", Evidence: evProj, Claims: cProj,
	}

	cache := NewClaimsReadCache(0)
	src := &ClaimsSource{
		Mode:      ClaimsReadOn,
		ReadCache: cache,
	}
	rBefore := ReadingFromEntriesResolved(src, eProj.ID, []*entry.Entry{eProj}, settle.ClaimsContext{})
	if rBefore.Reading.Groups[0].App.Place.Value != settle.TriUnstated {
		t.Fatalf("without KnownProjects expected TriUnstated, got %s", rBefore.Reading.Groups[0].App.Place.Value)
	}
	src.KnownProjects = []string{"project-alpha"}
	rAfter := ReadingFromEntriesResolved(src, eProj.ID, []*entry.Entry{eProj}, settle.ClaimsContext{})
	wantAfter := ReadingFromEntriesResolved(&ClaimsSource{Mode: ClaimsReadOn, KnownProjects: src.KnownProjects}, eProj.ID, []*entry.Entry{eProj}, settle.ClaimsContext{})
	if rAfter.Reading.Groups[0].App.Place.Value != settle.TriLimited || !reflect.DeepEqual(rAfter, wantAfter) {
		t.Fatalf("after replacing src.KnownProjects got %+v, want %+v", rAfter, wantAfter)
	}

	// 2. src.MainSpaceNames replacement on the same ClaimsSource must take effect immediately.
	evSpace := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-ms-1", Day: "2026-12-01",
		Space: "ops-main", Who: entry.WhoSelf, Role: "user",
		SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
	}}
	cSpace := entry.NewClaims()
	obsSpace, err := entry.NewClaimObs(
		entry.ClaimKey{Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-ms-1", "2026-12-01", false,
		[]entry.ClaimCoord{{S: "S1", Sp: "ops-main", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cSpace.Observe(obsSpace); err != nil {
		t.Fatal(err)
	}
	cSpace.SetSeen(evSpace)
	eSpace := &entry.Entry{
		ID: "synth-ms-e1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Synthetic space-scoped rule", Evidence: evSpace, Claims: cSpace,
	}
	src.MainSpaceNames = []string{"main"}
	msBefore := ReadingFromEntriesResolved(src, eSpace.ID, []*entry.Entry{eSpace}, settle.ClaimsContext{})
	src.MainSpaceNames = []string{"ops-main"}
	msAfter := ReadingFromEntriesResolved(src, eSpace.ID, []*entry.Entry{eSpace}, settle.ClaimsContext{})
	wantMSAfter := ReadingFromEntriesResolved(&ClaimsSource{Mode: ClaimsReadOn, KnownProjects: src.KnownProjects, MainSpaceNames: src.MainSpaceNames}, eSpace.ID, []*entry.Entry{eSpace}, settle.ClaimsContext{})
	if !reflect.DeepEqual(msAfter, wantMSAfter) || reflect.DeepEqual(msBefore, msAfter) {
		t.Fatalf("after replacing src.MainSpaceNames got %+v, want %+v", msAfter, wantMSAfter)
	}

	// 3. src.TodoClosed changes must take effect immediately.
	evTodo := []entry.Evidence{{
		Source: "S1", Ref: "chats/synth-td-1", Day: "2026-12-01",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
	}}
	cTodo := entry.NewClaims()
	obsTodo, err := entry.NewClaimObs(
		entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{Todo: "todo-synth-1"}},
		"", "", "chats/synth-td-1", "2026-12-01", false,
		[]entry.ClaimCoord{{S: "S1", Cls: string(entry.SessionDirectHuman), Ro: "user"}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cTodo.Observe(obsTodo); err != nil {
		t.Fatal(err)
	}
	cTodo.SetSeen(evTodo)
	eTodo := &entry.Entry{
		ID: "synth-td-e1", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.Behavior,
		Text: "Synthetic todo-bounded rule", Evidence: evTodo, Claims: cTodo,
	}
	tdOpen := ReadingFromEntriesResolved(src, eTodo.ID, []*entry.Entry{eTodo}, settle.ClaimsContext{})
	if tdOpen.Reading.Groups[0].App.Time.TodoEnd == nil || tdOpen.Reading.Groups[0].App.Time.TodoEnd.ResolvedAt != "" {
		t.Fatalf("expected unresolved TodoEnd, got %+v", tdOpen.Reading.Groups[0].App.Time.TodoEnd)
	}
	src.TodoClosed = map[string]string{"todo-synth-1": "2026-12-10"}
	tdClosed := ReadingFromEntriesResolved(src, eTodo.ID, []*entry.Entry{eTodo}, settle.ClaimsContext{})
	if tdClosed.Reading.Groups[0].App.Time.TodoEnd == nil || tdClosed.Reading.Groups[0].App.Time.TodoEnd.ResolvedAt != "2026-12-10" {
		t.Fatalf("after updating src.TodoClosed expected ResolvedAt=2026-12-10, got %+v", tdClosed.Reading.Groups[0].App.Time.TodoEnd)
	}

	// 4. src.CarrierAliases and empty CorrectionsVersion across sources sharing one ReadCache.
	corrOld := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-02T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     "synth-old-id",
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-beta"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-ca", Day: "2026-12-02", N: 1},
	})
	corrOther := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-03T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     eProj.ID,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-gamma"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: "S1", Ref: "chats/synth-ca2", Day: "2026-12-03", N: 1},
	})
	sharedCache := NewClaimsReadCache(0)
	srcCorrA := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Corrections:       []settle.ApplicabilityLogEvent{corrOld},
		CorrectionIndex:   settle.NewApplicabilityCorrectionIndex([]settle.ApplicabilityLogEvent{corrOld}),
		CorrectionsLoaded: true,
		KnownProjects:     []string{"project-alpha"},
		ReadCache:         sharedCache,
	}
	rNoAlias := ReadingFromEntriesResolved(srcCorrA, eProj.ID, []*entry.Entry{eProj}, settle.ClaimsContext{})
	if len(rNoAlias.Corrections) != 0 {
		t.Fatalf("without alias expected 0 corrections, got %d", len(rNoAlias.Corrections))
	}
	// Attach alias directly (empty fingerprint) -> cache key must still distinguish.
	srcCorrA.CarrierAliases = map[string][]settle.CorrectionAlias{
		eProj.ID: {{From: "synth-old-id", Kind: settle.CorrectionAliasMerged}},
	}
	rWithAlias := ReadingFromEntriesResolved(srcCorrA, eProj.ID, []*entry.Entry{eProj}, settle.ClaimsContext{})
	if len(rWithAlias.Corrections) != 1 {
		t.Fatalf("after attaching CarrierAliases expected 1 correction, got %d", len(rWithAlias.Corrections))
	}
	// Second ClaimsSource with empty CorrectionsVersion and a different 1-element Corrections slice.
	srcCorrB := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Corrections:       []settle.ApplicabilityLogEvent{corrOther},
		CorrectionIndex:   settle.NewApplicabilityCorrectionIndex([]settle.ApplicabilityLogEvent{corrOther}),
		CorrectionsLoaded: true,
		KnownProjects:     []string{"project-alpha"},
		ReadCache:         sharedCache,
	}
	rCorrB := ReadingFromEntriesResolved(srcCorrB, eProj.ID, []*entry.Entry{eProj}, settle.ClaimsContext{})
	if len(rCorrB.Corrections) != 1 || rCorrB.Corrections[0].Event.Place.Project != "project-gamma" {
		t.Fatalf("second ClaimsSource with empty CorrectionsVersion collided: %+v", rCorrB.Corrections)
	}

	// 5. Return value mutation isolation (both ResolvedReading and WireApplicability) + concurrent -race mutations.
	isoCache := NewClaimsReadCache(0)
	srcIso := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Corrections:       []settle.ApplicabilityLogEvent{corrOther},
		CorrectionIndex:   settle.NewApplicabilityCorrectionIndex([]settle.ApplicabilityLogEvent{corrOther}),
		CorrectionsLoaded: true,
		KnownProjects:     []string{"project-alpha", "project-gamma"},
		TodoClosed:        map[string]string{"todo-synth-1": "2026-12-20"},
		ReadCache:         isoCache,
	}
	baseRR := ReadingFromEntriesResolved(&ClaimsSource{
		Mode:              ClaimsReadOn,
		Corrections:       srcIso.Corrections,
		CorrectionIndex:   srcIso.CorrectionIndex,
		CorrectionsLoaded: true,
		KnownProjects:     srcIso.KnownProjects,
		TodoClosed:        srcIso.TodoClosed,
	}, eTodo.ID, []*entry.Entry{eTodo}, settle.ClaimsContext{})
	baseWire := settle.FoldForWire(baseRR.Reading, nil, "2026-12-15", true)
	baseWireWithExcl := settle.FoldForWire(rCorrB.Reading, rCorrB.Corrections, "2026-12-15", true)

	// Mutate miss result for ReadingFromEntriesResolved and FoldForWireCached.
	missRR := ReadingFromEntriesResolved(srcIso, eTodo.ID, []*entry.Entry{eTodo}, settle.ClaimsContext{})
	missRR.Reading.Groups[0].Group.ID = "mutated-group-id"
	hitRR := ReadingFromEntriesResolved(srcIso, eTodo.ID, []*entry.Entry{eTodo}, settle.ClaimsContext{})
	if !reflect.DeepEqual(hitRR, baseRR) {
		t.Fatalf("mutating miss ResolvedReading corrupted cache:\ngot:  %+v\nwant: %+v", hitRR, baseRR)
	}
	hitRR.Reading.Groups[0].Group.ID = "mutated-hit-id"
	hitRR2 := ReadingFromEntriesResolved(srcIso, eTodo.ID, []*entry.Entry{eTodo}, settle.ClaimsContext{})
	if !reflect.DeepEqual(hitRR2, baseRR) {
		t.Fatalf("mutating hit ResolvedReading corrupted cache:\ngot:  %+v\nwant: %+v", hitRR2, baseRR)
	}

	missW := FoldForWireCached(srcIso, eTodo.ID, baseRR.Reading, nil, "2026-12-15", true)
	if missW.When.End == nil {
		t.Fatal("expected non-nil When.End on todo-bounded wire block")
	}
	missW.When.End.Date = "1999-01-01"
	hitW := FoldForWireCached(srcIso, eTodo.ID, baseRR.Reading, nil, "2026-12-15", true)
	if !reflect.DeepEqual(hitW, baseWire) {
		t.Fatalf("mutating miss WireWhen.End corrupted cache:\ngot:  %+v\nwant: %+v", hitW, baseWire)
	}
	hitW.When.End.Date = "1998-01-01"
	hitW2 := FoldForWireCached(srcIso, eTodo.ID, baseRR.Reading, nil, "2026-12-15", true)
	if !reflect.DeepEqual(hitW2, baseWire) {
		t.Fatalf("mutating hit WireWhen.End corrupted cache:\ngot:  %+v\nwant: %+v", hitW2, baseWire)
	}

	// Concurrent readers mutating their own returned slices and pointers under -race.
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(gid int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				rr := ReadingFromEntriesResolved(srcCorrB, eProj.ID, []*entry.Entry{eProj}, settle.ClaimsContext{})
				if len(rr.Corrections) != 1 || rr.Corrections[0].Event.Place.Project != "project-gamma" {
					t.Errorf("concurrent ResolvedReading corrupted: %+v", rr.Corrections)
					return
				}
				rr.Corrections[0].Event.Place.Project = fmt.Sprintf("mutated-%d-%d", gid, i)
				rr.Reading.Groups = append(rr.Reading.Groups, settle.ClaimGroupReading{})

				w := FoldForWireCached(srcIso, eProj.ID, rCorrB.Reading, rCorrB.Corrections, "2026-12-15", true)
				if !reflect.DeepEqual(w, baseWireWithExcl) {
					t.Errorf("concurrent WireApplicability corrupted:\ngot:  %+v\nwant: %+v", w, baseWireWithExcl)
					return
				}
				if len(w.Where.Places) > 0 {
					w.Where.Places[0].ID = fmt.Sprintf("mut-%d", gid)
				}
				if len(w.Where.Excluded) > 0 {
					w.Where.Excluded[0].ID = fmt.Sprintf("mut-%d", gid)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestClaimsReadCache_TrimsInputFieldsAndPreservesOutputParity(t *testing.T) {
	t.Setenv(ClaimsReadEnv, "")

	const asOf = "2026-12-15"
	mainSpaces := []string{"main", "home-desk"}
	knownProjects := []string{"project-orchard", "project-foundry", "project-harbor"}

	makeEntry := func(id, project, text string, selfFact bool) *entry.Entry {
		ev := []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/" + id, Day: "2026-12-01",
			Workspace: project, Space: "home-desk", Who: entry.WhoSelf, Role: "user",
			SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement,
			Quote: "synthetic quote for " + id,
		}}
		c := entry.NewClaims()
		sc := []entry.ClaimScope{{K: entry.ScopeProject, N: project}}
		if selfFact {
			sc = []entry.ClaimScope{{K: entry.ScopeGlobal}}
		}
		obs, err := entry.NewClaimObs(
			entry.ClaimKey{Sc: sc, Ss: entry.ClaimStated, D: true},
			"", "", "chats/"+id, "2026-12-01", false,
			[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: project, Sp: "home-desk", Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
		)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.Observe(obs); err != nil {
			t.Fatal(err)
		}
		c.SetSeen(ev)
		e := &entry.Entry{
			ID: id, Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
			Status: entry.Stable, Origin: entry.SelfReport,
			Text: text, Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: project}},
			Evidence: ev, Claims: c,
		}
		if selfFact {
			e.Facet = entry.Persona
			e.Kind = entry.KindState
			e.Type = "role"
		}
		return e
	}

	eRule := makeEntry("synth-trim-rule", "project-orchard", "Synthetic rule verify build checks in project-orchard", false)
	eFact := makeEntry("synth-trim-fact", "project-foundry", "Synthetic self fact prefers short build logs", true)
	cls := &entry.Entry{
		ID: "synth-trim-cls", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Class,
		Status: entry.Stable, Origin: entry.SelfReport,
		Text: "Synthetic container rule for orchard and foundry", Members: []string{eRule.ID, eFact.ID},
	}
	byID := map[string]*entry.Entry{eRule.ID: eRule, eFact.ID: eFact, cls.ID: cls}

	corrEv := settle.FinalizeApplicabilityLogEvent(settle.ApplicabilityLogEvent{
		At:        "2026-12-02T00:00:00Z",
		Type:      settle.ApplicabilityNotHere,
		Group:     eRule.ID,
		Dimension: settle.CorrectionDimensionPlace,
		Place:     &settle.Place{System: settle.SystemPersona, Project: "project-harbor"},
		By:        settle.ApplicabilityByUser,
		Basis:     settle.ApplicabilityBasis{Kind: settle.BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-trim-c", Day: "2026-12-02", N: 1},
	})
	corrLog := []settle.ApplicabilityLogEvent{corrEv}
	corrIdx := settle.NewApplicabilityCorrectionIndex(corrLog)

	cache := NewClaimsReadCache(64)
	normMain := settle.NormalizeMainSpaceNames(mainSpaces)
	src := &ClaimsSource{
		Mode:              ClaimsReadOn,
		Lookup:            func(id string) *entry.Entry { return byID[id] },
		Corrections:       corrLog,
		CorrectionIndex:   corrIdx,
		CorrectionsLoaded: true,
		KnownProjects:     knownProjects,
		KnownProjectSet:   settle.BindKnownProjectSet(knownProjects),
		MainSpaceNames:    normMain,
		MainSpaceNameSet:  settle.BindMainSpaceNameSet(normMain),
		ReadCache:         cache,
	}

	checkTrimmed := func(label string, rr ResolvedReading, wantPersonFact bool) {
		t.Helper()
		if len(rr.Reading.Groups) == 0 {
			t.Fatalf("%s: expected non-empty groups", label)
		}
		for i, g := range rr.Reading.Groups {
			if g.Input.Evidence != nil || g.Input.Scopes != nil || g.Input.Corrections != nil || g.Input.KnownProjects != nil || g.Input.AddressedActors != nil {
				t.Fatalf("%s group[%d]: heavy Input slices not cleared: %+v", label, i, g.Input)
			}
			if g.Input.ID != "" || g.Input.Reach != "" || g.Input.Horizon != "" || g.Input.Vt != nil || g.Input.Seed != nil || g.Input.TodoEnd != nil {
				t.Fatalf("%s group[%d]: unused Input fields not cleared: %+v", label, i, g.Input)
			}
			if len(g.Input.MainSpaceNames) == 0 {
				t.Fatalf("%s group[%d]: MainSpaceNames must be preserved", label, i)
			}
			if !g.Input.MainSpaceNameSet.ValidFor(g.Input.MainSpaceNames) {
				t.Fatalf("%s group[%d]: MainSpaceNameSet must remain bound to MainSpaceNames", label, i)
			}
		}
		if wantPersonFact && !rr.Reading.Groups[0].Input.PersonFact {
			t.Fatalf("%s: expected PersonFact=true to be preserved", label)
		}
	}

	rrRuleMiss := ReadingFromEntriesResolved(src, eRule.ID, []*entry.Entry{eRule}, settle.ClaimsContext{})
	rrRuleHit := ReadingFromEntriesResolved(src, eRule.ID, []*entry.Entry{eRule}, settle.ClaimsContext{})
	checkTrimmed("rule-miss", rrRuleMiss, false)
	checkTrimmed("rule-hit", rrRuleHit, false)

	rrFactHit := ReadingFromEntriesResolved(src, eFact.ID, []*entry.Entry{eFact}, settle.ClaimsContext{})
	rrFactHit = ReadingFromEntriesResolved(src, eFact.ID, []*entry.Entry{eFact}, settle.ClaimsContext{})
	checkTrimmed("fact-hit", rrFactHit, true)

	rrCls := ReadingFromEntriesResolved(src, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
	rrClsHit := ReadingFromEntriesResolved(src, cls.ID, []*entry.Entry{cls}, settle.ClaimsContext{})
	checkTrimmed("cls-hit", rrClsHit, false)

	// Compare downstream consumer outputs byte-for-byte against raw untrimmed settle.ReadEntryClaims.
	rawCtx := ClaimsContextForEntry(eRule, settle.ClaimsContext{
		KnownProjects:    src.KnownProjects,
		KnownProjectSet:  src.KnownProjectSet,
		MainSpaceNames:   src.MainSpaceNames,
		MainSpaceNameSet: src.MainSpaceNameSet,
		Corrections:      rrRuleHit.Corrections,
	})
	rawReading := settle.ReadEntryClaims(eRule, eRule.Claims, entry.ClaimBirthChannel(eRule), rawCtx)

	sessions := []settle.SessionFacts{
		{Place: settle.Place{System: settle.SystemPersona}, MainConversation: true, Actor: settle.ActorMain, Now: asOf},
		{Place: settle.Place{System: settle.SystemPersona, Project: "project-orchard"}, Actor: settle.ActorWorker, Now: asOf},
		{Place: settle.Place{System: settle.SystemPersona, Project: "project-harbor"}, Actor: settle.ActorWorker, Now: asOf},
	}
	for _, sess := range sessions {
		gotM := settle.MatchClaims(rrRuleHit.Reading, sess)
		wantM := settle.MatchClaims(rawReading, sess)
		if !reflect.DeepEqual(gotM, wantM) {
			t.Fatalf("MatchClaims diverged for session %+v:\ngot:  %+v\nwant: %+v", sess, gotM, wantM)
		}
	}
	gotWire := settle.FoldForWire(rrRuleHit.Reading, rrRuleHit.Corrections, asOf, true)
	wantWire := settle.FoldForWire(rawReading, rrRuleHit.Corrections, asOf, true)
	if !reflect.DeepEqual(gotWire, wantWire) {
		t.Fatalf("FoldForWire diverged:\ngot:  %+v\nwant: %+v", gotWire, wantWire)
	}
	if gotDig, wantDig := settle.ClaimsReadingFoldDigest(rrRuleHit.Reading), settle.ClaimsReadingFoldDigest(rawReading); gotDig != wantDig {
		t.Fatalf("ClaimsReadingFoldDigest = %q, want %q", gotDig, wantDig)
	}
	gotVt, gotExp, gotNotYet := settle.ClaimsEffectiveValidTime(rrRuleHit.Reading, rrRuleHit.Corrections, asOf)
	wantVt, wantExp, wantNotYet := settle.ClaimsEffectiveValidTime(rawReading, rrRuleHit.Corrections, asOf)
	if !reflect.DeepEqual(gotVt, wantVt) || gotExp != wantExp || gotNotYet != wantNotYet {
		t.Fatalf("ClaimsEffectiveValidTime diverged: got=(%+v,%v,%v) want=(%+v,%v,%v)", gotVt, gotExp, gotNotYet, wantVt, wantExp, wantNotYet)
	}
	gotPart, gotPartReason := settle.ReadingHasUserPartialExclusion(rrRuleHit.Reading, rrRuleHit.Corrections, asOf)
	wantPart, wantPartReason := settle.ReadingHasUserPartialExclusion(rawReading, rrRuleHit.Corrections, asOf)
	if gotPart != wantPart || gotPartReason != wantPartReason {
		t.Fatalf("ReadingHasUserPartialExclusion diverged: got=(%v,%q) want=(%v,%q)", gotPart, gotPartReason, wantPart, wantPartReason)
	}
	gotLines, _ := FormatLines([]Item{{
		ID: eRule.ID, Lane: "contract", Body: eRule.Text, Reading: &rrRuleHit.Reading, Corrections: rrRuleHit.Corrections,
	}}, Options{Now: asOf, Lang: "en"})
	wantLines, _ := FormatLines([]Item{{
		ID: eRule.ID, Lane: "contract", Body: eRule.Text, Reading: &rawReading, Corrections: rrRuleHit.Corrections,
	}}, Options{Now: asOf, Lang: "en"})
	if !reflect.DeepEqual(gotLines, wantLines) {
		t.Fatalf("FormatLines diverged:\ngot:  %+v\nwant: %+v", gotLines, wantLines)
	}
	if !reflect.DeepEqual(rrCls, rrClsHit) {
		t.Fatalf("container miss vs hit diverged")
	}

	// Without a ReadCache the on-mode fallback must still trim heavy Input fields.
	srcNoCache := *src
	srcNoCache.ReadCache = nil
	rrNoCache := ReadingFromEntriesResolved(&srcNoCache, eRule.ID, []*entry.Entry{eRule}, settle.ClaimsContext{})
	checkTrimmed("no-read-cache", rrNoCache, false)

	// Dead merge-chain members appended to a live member take the same trim path.
	dead := &entry.Entry{
		ID: "synth-trim-dead", Facet: entry.Workflow, Kind: entry.KindRule, Grain: entry.Action,
		Status: entry.Stable, Origin: entry.SelfReport, Text: "Synthetic superseded rule",
		MergedInto: "missing-survivor", First: "2026-10-01", Last: "2026-10-02", Count: 1,
	}
	rrMixed := ReadingFromEntriesResolved(src, "synth-trim-mixed", []*entry.Entry{eRule, dead}, settle.ClaimsContext{})
	checkTrimmed("live-plus-dead-members", rrMixed, false)

	rrDeadOnly := ReadingFromEntriesResolved(&srcNoCache, dead.ID, []*entry.Entry{dead}, settle.ClaimsContext{})
	if len(rrDeadOnly.Reading.Groups) != 0 {
		t.Fatalf("dead-only merge chain must resolve to no claim groups, got %+v", rrDeadOnly.Reading.Groups)
	}
}

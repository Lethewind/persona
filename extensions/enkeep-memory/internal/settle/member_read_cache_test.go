package settle

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func makeSynthLeafEntry(id, proj, day string) *entry.Entry {
	ev := []entry.Evidence{{
		Source:       entry.SrcAssistant,
		Ref:          "chats/synth-" + id,
		Day:          day,
		N:            1,
		Workspace:    proj,
		Who:          entry.WhoSelf,
		Role:         "user",
		SessionClass: entry.SessionDirectHuman,
		Authority:    entry.AuthDirectSelfStatement,
	}}
	cl := entry.NewClaims()
	obs, err := entry.NewClaimObs(
		entry.ClaimKey{Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: proj}}, Ss: entry.ClaimStated, D: true},
		"", "", "chats/synth-"+id, day, false,
		[]entry.ClaimCoord{{S: entry.SrcAssistant, Ws: proj, Cls: string(entry.SessionDirectHuman), Au: string(entry.AuthDirectSelfStatement), Ro: "user"}},
	)
	if err != nil {
		panic(err)
	}
	if _, err := cl.Observe(obs); err != nil {
		panic(err)
	}
	cl.SetSeen(ev)
	return &entry.Entry{
		ID:       id,
		Facet:    entry.Workflow,
		Kind:     entry.KindRule,
		Grain:    entry.Action,
		Status:   entry.Stable,
		Origin:   entry.Behavior,
		Text:     "【合成样例】果园仓库盘点规则 " + id,
		First:    day,
		Last:     day,
		Count:    1,
		Evidence: ev,
		Claims:   cl,
	}
}

func makeSynthColdLeaf(id, proj, day string) *entry.ColdClaimMember {
	e := makeSynthLeafEntry(id, proj, day)
	return &entry.ColdClaimMember{
		ID:     id,
		Groups: e.Claims.G,
	}
}

func TestMemberReadCacheHardCapsAndDegradationParity(t *testing.T) {
	const day = "2026-12-14"
	known := []string{"orchard-north", "orchard-south", "library-east", "kitchen-west"}
	kpSet := BindKnownProjectSet(known)
	ms := []string{"main"}
	msSet := BindMainSpaceNameSet(ms)
	ctxDigest := MemberCacheContextDigest(known, ms, nil)

	const totalLeaves = 16
	hotLeaves := make([]*entry.Entry, totalLeaves)
	coldLeaves := make([]*entry.ColdClaimMember, totalLeaves)
	hotByID := make(map[string]*entry.Entry, totalLeaves)
	for i := 0; i < totalLeaves; i++ {
		proj := known[i%len(known)]
		hotLeaves[i] = makeSynthLeafEntry(fmt.Sprintf("hot-%02d", i), proj, day)
		hotByID[hotLeaves[i].ID] = hotLeaves[i]
		coldLeaves[i] = makeSynthColdLeaf(fmt.Sprintf("cold-%02d", i), proj, day)
	}
	coldFallback := &entry.ColdClaimMember{
		ID: "cold-fallback",
		Fallback: &entry.ColdClaimFallback{
			Scopes:   []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-north"}},
			Evidence: hotLeaves[0].Evidence,
		},
	}

	buildMembers := func(i int) []ClaimsMember {
		return []ClaimsMember{
			{ID: hotLeaves[i].ID, Entry: hotLeaves[i], Claims: hotLeaves[i].Claims, Born: entry.ClaimBirthChannel(hotLeaves[i])},
			{ID: coldLeaves[i].ID, ColdSummary: coldLeaves[i], ColdSummaryResident: true},
			{ID: coldFallback.ID, ColdSummary: coldFallback, ColdSummaryResident: true},
		}
	}

	isResident := func(e *entry.Entry) bool {
		return e != nil && hotByID[e.ID] == e
	}
	trimReadingInputs := func(r ClaimsReading) ClaimsReading {
		if len(r.Groups) == 0 {
			return r
		}
		groups := make([]ClaimGroupReading, len(r.Groups))
		for i, g := range r.Groups {
			g.Input = ApplicabilityInput{
				ID:               g.Input.ID,
				PersonFact:       g.Input.PersonFact,
				MainSpaceNames:   g.Input.MainSpaceNames,
				MainSpaceNameSet: g.Input.MainSpaceNameSet,
			}
			groups[i] = g
		}
		r.Groups = groups
		return r
	}

	baseCtx := func(cid string, cache *MemberReadCache) ClaimsContext {
		ctx := ClaimsContext{
			ID:               cid,
			KnownProjects:    known,
			KnownProjectSet:  kpSet,
			MainSpaceNames:   ms,
			MainSpaceNameSet: msSet,
		}
		if cache != nil {
			ctx.MemberCache = cache
			ctx.MemberCacheCtxDigest = ctxDigest
			ctx.MemberCacheResident = isResident
		}
		return ctx
	}

	// 1. Entry-count hard cap: maxEntries = 4, verify truncation & exact parity across distinct container IDs.
	countCache := NewMemberReadCache(4, DefaultMemberReadCacheMaxBytes)
	for pass := 0; pass < 2; pass++ {
		for i := 0; i < totalLeaves; i++ {
			cid := fmt.Sprintf("container-%d-%02d", pass, i)
			members := buildMembers(i)
			got := ReadClaimsMembers(members, baseCtx(cid, countCache))
			want := ReadClaimsMembers(members, baseCtx(cid, nil))
			if !reflect.DeepEqual(trimReadingInputs(got), trimReadingInputs(want)) {
				t.Fatalf("count-capped MemberReadCache mismatch for %s:\ngot:  %+v\nwant: %+v", cid, got, want)
			}
			if ClaimsReadingFoldHash(got) != ClaimsReadingFoldHash(want) {
				t.Fatalf("count-capped MemberReadCache fold hash mismatch for %s", cid)
			}
			wGot := FoldForWire(got, nil, day, true)
			wWant := FoldForWire(want, nil, day, true)
			if !reflect.DeepEqual(wGot, wWant) {
				t.Fatalf("count-capped MemberReadCache FoldForWire mismatch for %s", cid)
			}
		}
	}
	if gotLen := countCache.Len(); gotLen != 4 {
		t.Fatalf("countCache.Len() = %d, want exactly 4 (hard entry cap + verified truncation)", gotLen)
	}

	// 2. Byte hard cap: maxBytes = 6000, verify accurate unsafe.Sizeof accounting never exceeds cap and truncates.
	byteCache := NewMemberReadCache(1024, 6000)
	for i := 0; i < totalLeaves; i++ {
		cid := fmt.Sprintf("byte-container-%02d", i)
		members := buildMembers(i)
		got := ReadClaimsMembers(members, baseCtx(cid, byteCache))
		want := ReadClaimsMembers(members, baseCtx(cid, nil))
		if !reflect.DeepEqual(trimReadingInputs(got), trimReadingInputs(want)) {
			t.Fatalf("byte-capped MemberReadCache mismatch for %s", cid)
		}
	}
	if b := byteCache.Bytes(); b <= 0 || b > 6000 {
		t.Fatalf("byteCache.Bytes() = %d, want in (0, 6000]", b)
	}
	if n := byteCache.Len(); n == 0 || n >= totalLeaves*2 {
		t.Fatalf("byteCache.Len() = %d, expected byte-cap truncation in (0, %d)", n, totalLeaves*2)
	}

	// 3. Concurrency safety under -race with shared leaves across distinct container IDs.
	sharedCache := NewMemberReadCache(64, DefaultMemberReadCacheMaxBytes)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < totalLeaves; i++ {
				cid := fmt.Sprintf("race-w%d-c%02d", worker, i)
				members := buildMembers(i)
				got := ReadClaimsMembers(members, baseCtx(cid, sharedCache))
				want := ReadClaimsMembers(members, baseCtx(cid, nil))
				if !reflect.DeepEqual(trimReadingInputs(got), trimReadingInputs(want)) {
					t.Errorf("concurrent MemberReadCache mismatch for %s", cid)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	sharedCache.Clear()
	if sharedCache.Len() != 0 || sharedCache.Bytes() != 0 {
		t.Fatalf("expected Clear() to zero cache, got len=%d bytes=%d", sharedCache.Len(), sharedCache.Bytes())
	}
}

func TestMemberReadCache_SkipsColdDecodedAndTrimsInputParity(t *testing.T) {
	const day = "2026-12-14"
	known := []string{"orchard-north", "library-east"}
	kpSet := BindKnownProjectSet(known)
	ms := []string{"main"}
	msSet := BindMainSpaceNameSet(ms)
	ctxDigest := MemberCacheContextDigest(known, ms, nil)

	resHotLeaf := makeSynthLeafEntry("synth-res-hot-leaf", "orchard-north", day)
	coldDecodedLeaf := makeSynthLeafEntry("synth-cold-decoded-leaf", "library-east", day)
	// A freshly decoded copy with the same ID as a resident hot leaf but a distinct pointer.
	clonedHotLeaf := makeSynthLeafEntry(resHotLeaf.ID, "orchard-north", day)

	coldContainerLeaf := makeSynthColdLeaf("synth-cold-host-leaf", "library-east", day)
	coldDecodedContainer := &entry.Entry{
		ID:      "synth-cold-decoded-container",
		Facet:   entry.Workflow,
		Kind:    entry.KindRule,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "【合成样例】冷解码容器条目",
		First:   day,
		Last:    day,
		Count:   2,
		Members: []string{coldDecodedLeaf.ID, coldContainerLeaf.ID},
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims:        []entry.ColdClaimMember{*coldContainerLeaf},
		},
	}

	resColdLeaf := makeSynthColdLeaf("synth-res-host-cold-leaf", "library-east", day)
	resContainer := &entry.Entry{
		ID:      "synth-res-container",
		Facet:   entry.Workflow,
		Kind:    entry.KindRule,
		Grain:   entry.Class,
		Status:  entry.Stable,
		Origin:  entry.Behavior,
		Text:    "【合成样例】常驻热容器条目",
		First:   day,
		Last:    day,
		Count:   2,
		Members: []string{resHotLeaf.ID, resColdLeaf.ID},
		MemberSummary: &entry.MemberSummary{
			ColdClaimsVersion: entry.ColdClaimsSummaryVersion,
			ColdClaims:        []entry.ColdClaimMember{*resColdLeaf},
		},
	}

	hotMap := map[string]*entry.Entry{
		resHotLeaf.ID:   resHotLeaf,
		resContainer.ID: resContainer,
	}
	hotLookup := func(id string) *entry.Entry { return hotMap[id] }
	allLookup := func(id string) *entry.Entry {
		if e := hotMap[id]; e != nil {
			return e
		}
		switch id {
		case coldDecodedLeaf.ID:
			return coldDecodedLeaf
		case coldDecodedContainer.ID:
			return coldDecodedContainer
		}
		return nil
	}
	isResident := func(e *entry.Entry) bool { return e != nil && hotMap[e.ID] == e }

	cache := NewMemberReadCache(64, DefaultMemberReadCacheMaxBytes)
	makeCtx := func(cid string, withCache, withResident bool) ClaimsContext {
		ctx := ClaimsContext{
			ID:               cid,
			KnownProjects:    known,
			KnownProjectSet:  kpSet,
			MainSpaceNames:   ms,
			MainSpaceNameSet: msSet,
		}
		if withCache {
			ctx.MemberCache = cache
			ctx.MemberCacheCtxDigest = ctxDigest
			if withResident {
				ctx.MemberCacheResident = isResident
			}
		}
		return ctx
	}

	// 1. Cold-decoded transient leaf must never enter MemberReadCache.
	coldMembers := BuildContractMembersWithHotLookup([]*entry.Entry{coldDecodedLeaf}, allLookup, hotLookup, nil, entry.ClaimBirthChannel, true)
	gotColdLeaf := ReadClaimsMembers(coldMembers, makeCtx(coldDecodedLeaf.ID, true, true))
	wantColdLeaf := ReadClaimsMembers(coldMembers, makeCtx(coldDecodedLeaf.ID, false, false))
	if !reflect.DeepEqual(gotColdLeaf, wantColdLeaf) {
		t.Fatalf("cold-decoded leaf parity mismatch")
	}
	if cache.Len() != 0 || cache.Bytes() != 0 {
		t.Fatalf("cold-decoded leaf entered MemberReadCache: len=%d bytes=%d, want 0/0", cache.Len(), cache.Bytes())
	}

	// 2. Same-ID cloned pointer (not identical to hotMap[id]) must never enter MemberReadCache.
	clonedMembers := BuildContractMembersWithHotLookup([]*entry.Entry{clonedHotLeaf}, allLookup, hotLookup, nil, entry.ClaimBirthChannel, true)
	_ = ReadClaimsMembers(clonedMembers, makeCtx(clonedHotLeaf.ID, true, true))
	if cache.Len() != 0 || cache.Bytes() != 0 {
		t.Fatalf("non-resident cloned pointer entered MemberReadCache: len=%d bytes=%d, want 0/0", cache.Len(), cache.Bytes())
	}

	// 3. Cold-decoded container (with ColdClaims) must never enter MemberReadCache.
	coldContMembers := BuildContractMembersWithHotLookup([]*entry.Entry{coldDecodedContainer}, allLookup, hotLookup, nil, entry.ClaimBirthChannel, true)
	gotColdCont := ReadClaimsMembers(coldContMembers, makeCtx(coldDecodedContainer.ID, true, true))
	wantColdCont := ReadClaimsMembers(coldContMembers, makeCtx(coldDecodedContainer.ID, false, false))
	if !reflect.DeepEqual(gotColdCont, wantColdCont) {
		t.Fatalf("cold-decoded container parity mismatch")
	}
	if cache.Len() != 0 || cache.Bytes() != 0 {
		t.Fatalf("cold-decoded container ColdClaims entered MemberReadCache: len=%d bytes=%d, want 0/0", cache.Len(), cache.Bytes())
	}

	// 4. Fail-closed: nil MemberCacheResident never caches hot entries.
	resHotMembers := []ClaimsMember{{ID: resHotLeaf.ID, Entry: resHotLeaf, Claims: resHotLeaf.Claims, Born: entry.ClaimBirthChannel(resHotLeaf)}}
	_ = ReadClaimsMembers(resHotMembers, makeCtx("nil-resident-check", true, false))
	if cache.Len() != 0 || cache.Bytes() != 0 {
		t.Fatalf("nil MemberCacheResident cached hot entry: len=%d bytes=%d, want 0/0", cache.Len(), cache.Bytes())
	}

	// 5. Resident container with hot leaf + resident ColdClaims populates MemberReadCache with trimmed Inputs
	//    and produces byte-for-byte identical FoldForWire JSON, fold hash, and MatchClaims across sessions.
	resMembers := BuildContractMembersWithHotLookup([]*entry.Entry{resContainer}, allLookup, hotLookup, nil, entry.ClaimBirthChannel, true)
	_ = ReadClaimsMembers(resMembers, makeCtx("res-pass-1", true, true))
	if cache.Len() != 2 || cache.Bytes() <= 0 {
		t.Fatalf("resident container should cache 2 members (hot + resident cold), got len=%d bytes=%d", cache.Len(), cache.Bytes())
	}
	gotHit := ReadClaimsMembers(resMembers, makeCtx("res-pass-2", true, true))
	wantUncached := ReadClaimsMembers(resMembers, makeCtx("res-pass-2", false, false))
	for i, g := range gotHit.Groups {
		if g.Input.Evidence != nil || g.Input.Scopes != nil || g.Input.KnownProjects != nil || g.Input.Corrections != nil || g.Input.AddressedActors != nil {
			t.Fatalf("cached hit group[%d] retained heavy Input fields: %+v", i, g.Input)
		}
	}
	if ClaimsReadingFoldHash(gotHit) != ClaimsReadingFoldHash(wantUncached) {
		t.Fatalf("trimmed cached hit fold hash differs from uncached baseline")
	}
	gotWireJSON, err := json.Marshal(FoldForWire(gotHit, nil, day, true))
	if err != nil {
		t.Fatal(err)
	}
	wantWireJSON, err := json.Marshal(FoldForWire(wantUncached, nil, day, true))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotWireJSON) != string(wantWireJSON) {
		t.Fatalf("trimmed cached FoldForWire JSON mismatch:\ngot:  %s\nwant: %s", gotWireJSON, wantWireJSON)
	}
	sessions := []SessionFacts{
		{Place: Place{System: SystemPersona, Project: "orchard-north"}, Actor: ActorMain, Now: day},
		{Place: Place{System: SystemPersona, Project: "library-east"}, Actor: ActorWorker, Now: day},
		{Place: Place{System: SystemPersona, Project: "kitchen-west"}, Actor: ActorMain, Now: day},
		{Place: Place{System: SystemPersona}, MainConversation: true, Actor: ActorMain, Now: day},
	}
	for _, s := range sessions {
		mGot := MatchClaims(gotHit, s)
		mWant := MatchClaims(wantUncached, s)
		if !reflect.DeepEqual(mGot, mWant) {
			t.Fatalf("MatchClaims mismatch for session %+v:\ngot:  %+v\nwant: %+v", s, mGot, mWant)
		}
	}

	// 6. Hot key sensitivity: mutating entry fields (ValidFrom/Scopes) must not return stale cached readings.
	legacyLeaf := makeSynthLeafEntry("synth-hotkey-legacy", "orchard-north", day)
	legacyLeaf.Claims = nil // force LegacyClaims path that depends on Scopes / ValidFrom
	legacyLeaf.Scopes = []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-north"}}
	hotMap[legacyLeaf.ID] = legacyLeaf
	legacyMembers := []ClaimsMember{{ID: legacyLeaf.ID, Entry: legacyLeaf, Born: entry.ClaimBirthChannel(legacyLeaf)}}
	rBefore := ReadClaimsMembers(legacyMembers, makeCtx("hotkey-1", true, true))
	if len(rBefore.Groups) == 0 {
		t.Fatalf("expected non-empty groups for legacyLeaf before mutation")
	}
	legacyLeaf.ValidFrom = "2026-12-20"
	rAfterVF := ReadClaimsMembers(legacyMembers, makeCtx("hotkey-1", true, true))
	if len(rAfterVF.Groups) == 0 {
		t.Fatalf("expected non-empty groups for legacyLeaf after ValidFrom mutation")
	}
	if reflect.DeepEqual(rBefore.Groups[0].App.Time, rAfterVF.Groups[0].App.Time) {
		t.Fatalf("expected hot key to distinguish ValidFrom change, got identical Time=%+v", rAfterVF.Groups[0].App.Time)
	}
	legacyLeaf.Scopes = append(legacyLeaf.Scopes, entry.Scope{Kind: entry.ScopeProject, Name: "library-east"})
	rAfterScopes := ReadClaimsMembers(legacyMembers, makeCtx("hotkey-1", true, true))
	if len(rAfterScopes.Groups) == 0 || len(rAfterScopes.Groups[0].App.Place.LimitedTo) != 2 {
		t.Fatalf("expected hot key to distinguish Scopes length change, got %+v", rAfterScopes.Groups)
	}
}

func TestNoCorrectionFastPathsAllocBounds(t *testing.T) {
	if raceEnabled {
		t.Skip("allocation bounds skipped under -race")
	}
	const day = "2026-12-14"
	known := []string{"orchard-north"}
	kpSet := BindKnownProjectSet(known)
	ms := []string{"main"}
	msSet := BindMainSpaceNameSet(ms)

	if allocs := testing.AllocsPerRun(200, func() {
		st := replayApplicabilityCorrections(nil)
		if st.placeExcludeAll || st.actorExcludeAll {
			t.Fatal("unexpected excludeAll")
		}
	}); allocs != 0 {
		t.Fatalf("replayApplicabilityCorrections(nil) allocs = %.1f, want 0", allocs)
	}

	leaf := makeSynthLeafEntry("alloc-leaf-1", "orchard-north", day)
	if allocs := testing.AllocsPerRun(200, func() {
		msOut := BuildContractMembersWithHotLookup([]*entry.Entry{leaf}, nil, nil, nil, entry.ClaimBirthChannel, true)
		if len(msOut) != 1 || msOut[0].ID != leaf.ID {
			t.Fatal("unexpected contract member")
		}
	}); allocs > 2 {
		t.Fatalf("BuildContractMembersWithHotLookup(single leaf, no corr) allocs = %.1f, want <= 2", allocs)
	}

	in := ApplicabilityInput{
		ID:               "alloc-in-1",
		Scopes:           []entry.Scope{{Kind: entry.ScopeProject, Name: "orchard-north"}},
		Evidence:         leaf.Evidence,
		KnownProjects:    known,
		KnownProjectSet:  kpSet,
		MainSpaceNames:   ms,
		MainSpaceNameSet: msSet,
	}
	if allocs := testing.AllocsPerRun(200, func() {
		app := ComputeApplicability(in)
		if app.Place.Value != TriLimited || len(app.Place.LimitedTo) != 1 {
			t.Fatalf("unexpected applicability: %+v", app)
		}
	}); allocs > 16 {
		t.Fatalf("ComputeApplicability(no corrections) allocs = %.1f, want <= 16", allocs)
	}
}

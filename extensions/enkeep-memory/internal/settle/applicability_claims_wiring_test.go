package settle

import (
	"errors"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestNormalizeMainSpaceNames(t *testing.T) {
	if got := NormalizeMainSpaceNames(nil); !reflect.DeepEqual(got, []string{"main"}) {
		t.Fatalf("empty names = %v, want [main]", got)
	}
	got := NormalizeMainSpaceNames([]string{" Main ", "home", "HOME", "main"})
	want := []string{"home", "main"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized names = %v, want %v", got, want)
	}
}

func TestKnownProjectsFromKB(t *testing.T) {
	if got := KnownProjectsFromKB(nil); got != nil {
		t.Fatalf("empty KB projects = %v, want nil", got)
	}
	got := KnownProjectsFromKB([]entry.KBProject{
		{ID: "kb-1", Name: "Garden Beds", Aliases: []string{"beds", " "}},
		{ID: "kb-2", Name: " Pantry Shelves "},
	})
	want := []string{"kb-1", "Garden Beds", "beds", "kb-2", "Pantry Shelves"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("KnownProjectsFromKB = %v, want %v", got, want)
	}
}

func TestClaimsEffectiveValidTimeAndAllExpired(t *testing.T) {
	// 1. Mixed open group + expired group: union is open (nil), not expired.
	cMixed := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-ev1a", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-pantry"), Ss: entry.ClaimStated},
			unit: "chats/synth-ev1b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")},
		},
	)
	vt, expired, notYet := ClaimsEffectiveValidTime(ReadClaims(cMixed, ClaimsContext{ID: "synth-ev-mixed"}), nil, "2026-12-15")
	if vt != nil || expired || notYet {
		t.Fatalf("mixed open+expired: vt=%+v expired=%v notYet=%v, want nil/false/false", vt, expired, notYet)
	}

	// 2. All groups expired at different dates: union takes max end and expires after max end.
	cBothEnd := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-01", U: "2026-12-10"}},
			unit: "chats/synth-ev2a", day: "2026-11-28", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-pantry"), Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-05", U: "2026-12-20"}},
			unit: "chats/synth-ev2b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")},
		},
	)
	rBoth := ReadClaims(cBothEnd, ClaimsContext{ID: "synth-ev-both"})
	vt, expired, notYet = ClaimsEffectiveValidTime(rBoth, nil, "2026-12-15")
	wantVt := &entry.ValidTime{F: "2026-12-01", T: "2026-12-20"}
	if !reflect.DeepEqual(vt, wantVt) || expired || notYet {
		t.Fatalf("mid-window: vt=%+v expired=%v notYet=%v, want %+v/false/false", vt, expired, notYet, wantVt)
	}
	vt, expired, notYet = ClaimsEffectiveValidTime(rBoth, nil, "2026-12-20")
	if !reflect.DeepEqual(vt, wantVt) || !expired || notYet {
		t.Fatalf("past max end: vt=%+v expired=%v notYet=%v, want %+v/true/false", vt, expired, notYet, wantVt)
	}
	exp2, notYet2 := ClaimsAllExpired(rBoth, nil, "2026-12-20")
	if !exp2 || notYet2 {
		t.Fatalf("ClaimsAllExpired must match ClaimsEffectiveValidTime: expired=%v notYet=%v", exp2, notYet2)
	}

	// 3. Disjoint windows [Dec 1, Dec 10) and [Dec 20, Dec 30) at Dec 15:
	// union covers [Dec 1, Dec 30), and retirement must see notYetStarted (not expired).
	cDisjoint := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-01", U: "2026-12-10"}},
			unit: "chats/synth-ev3a", day: "2026-11-28", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-pantry"), Ss: entry.ClaimStated, T: &entry.ClaimTime{F: "2026-12-20", U: "2026-12-30"}},
			unit: "chats/synth-ev3b", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-pantry")},
		},
	)
	vt, expired, notYet = ClaimsEffectiveValidTime(ReadClaims(cDisjoint, ClaimsContext{ID: "synth-ev-disjoint"}), nil, "2026-12-15")
	if !reflect.DeepEqual(vt, &entry.ValidTime{F: "2026-12-01", T: "2026-12-30"}) || expired || !notYet {
		t.Fatalf("disjoint gap: vt=%+v expired=%v notYet=%v, want [Dec1,Dec30)/false/true", vt, expired, notYet)
	}

	// 4. Expired group reopened by a later direct sighting without time stance:
	// union becomes open (nil) and active.
	cReopened := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-ev4a", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
		},
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-ev4b", day: "2026-12-12", rows: []entry.ClaimCoord{mainRow()},
		},
	)
	vt, expired, notYet = ClaimsEffectiveValidTime(ReadClaims(cReopened, ClaimsContext{ID: "synth-ev-reopened"}), nil, "2026-12-15")
	if vt != nil || expired || notYet {
		t.Fatalf("reopened entry: vt=%+v expired=%v notYet=%v, want nil/false/false", vt, expired, notYet)
	}

	// 5. Initially open group later narrowed with an explicit end date:
	// union carries the later end date and expires after it.
	cLaterEnd := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-ev5a", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
		},
		obsSpec{
			key:  entry.ClaimKey{Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-ev5b", day: "2026-12-05", rows: []entry.ClaimCoord{mainRow()},
		},
	)
	vt, expired, notYet = ClaimsEffectiveValidTime(ReadClaims(cLaterEnd, ClaimsContext{ID: "synth-ev-later-end"}), nil, "2026-12-15")
	if !reflect.DeepEqual(vt, &entry.ValidTime{T: "2026-12-10"}) || !expired || notYet {
		t.Fatalf("later end entry: vt=%+v expired=%v notYet=%v, want {T:2026-12-10}/true/false", vt, expired, notYet)
	}
}

func TestCheckHubSystemMappingAndFoldForWireForHub(t *testing.T) {
	for _, id := range []string{"", " ", "persona", "Persona"} {
		if err := CheckHubSystemMapping(id); err != nil {
			t.Fatalf("CheckHubSystemMapping(%q) unexpected error: %v", id, err)
		}
	}
	if err := CheckHubSystemMapping("other-hub"); !errors.Is(err, ErrHubSystemMismatch) {
		t.Fatalf("CheckHubSystemMapping(other-hub) = %v, want ErrHubSystemMismatch", err)
	}
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-hub-map", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	r := ReadClaims(c, ClaimsContext{ID: "synth-hub-map"})
	wOK, err := FoldForWireForHub(r, nil, "2026-12-15", false, "persona")
	if err != nil || wOK.NoSend {
		t.Fatalf("FoldForWireForHub(persona) = (%+v, %v), want sendable without error", wOK, err)
	}
	wBad, err := FoldForWireForHub(r, nil, "2026-12-15", false, "other-hub")
	if !errors.Is(err, ErrHubSystemMismatch) || !wBad.NoSend {
		t.Fatalf("FoldForWireForHub(other-hub) = (%+v, %v), want NoSend + ErrHubSystemMismatch", wBad, err)
	}
}

func TestContractTopEntriesPrunesCoveredMembers(t *testing.T) {
	leaf := &entry.Entry{ID: "synth-leaf", Status: entry.Stable, Grain: entry.Action}
	inner := &entry.Entry{ID: "synth-inner", Status: entry.Stable, Grain: entry.Class, Members: []string{leaf.ID}}
	outer := &entry.Entry{ID: "synth-outer", Status: entry.Stable, Grain: entry.Abstract, Members: []string{inner.ID}}
	standalone := &entry.Entry{ID: "synth-alone", Status: entry.Stable, Grain: entry.Action}
	byID := map[string]*entry.Entry{
		leaf.ID:       leaf,
		inner.ID:      inner,
		outer.ID:      outer,
		standalone.ID: standalone,
	}
	lookup := func(id string) *entry.Entry { return byID[id] }

	// Two-level [inner, leaf, standalone] contracts to [inner, standalone]
	// because inner reads leaf directly at depth 2.
	gotTwo := ContractTopEntries([]*entry.Entry{inner, leaf, standalone, leaf}, lookup)
	gotTwoIDs := make([]string, len(gotTwo))
	for i, e := range gotTwo {
		gotTwoIDs[i] = e.ID
	}
	wantTwoIDs := []string{inner.ID, standalone.ID}
	if !reflect.DeepEqual(gotTwoIDs, wantTwoIDs) {
		t.Fatalf("ContractTopEntries(two-level) = %v, want %v", gotTwoIDs, wantTwoIDs)
	}

	// Three-level [outer, inner, leaf, standalone] contracts to [outer, standalone]
	// because BuildContractMembers expands up to claimsMemberMaxDepth (6), so
	// outer reaches both inner and leaf directly.
	gotThree := ContractTopEntries([]*entry.Entry{outer, inner, leaf, standalone, leaf}, lookup)
	gotThreeIDs := make([]string, len(gotThree))
	for i, e := range gotThree {
		gotThreeIDs[i] = e.ID
	}
	wantThreeIDs := []string{outer.ID, standalone.ID}
	if !reflect.DeepEqual(gotThreeIDs, wantThreeIDs) {
		t.Fatalf("ContractTopEntries(three-level) = %v, want %v", gotThreeIDs, wantThreeIDs)
	}

	// [outer, leaf] contracts to [outer] because outer reaches leaf via inner within depth 6.
	gotSkip := ContractTopEntries([]*entry.Entry{outer, leaf}, lookup)
	gotSkipIDs := make([]string, len(gotSkip))
	for i, e := range gotSkip {
		gotSkipIDs[i] = e.ID
	}
	if !reflect.DeepEqual(gotSkipIDs, []string{outer.ID}) {
		t.Fatalf("ContractTopEntries(outer+leaf) = %v, want [%s]", gotSkipIDs, outer.ID)
	}

	// Standalone leaf without its container stays intact.
	gotSolo := ContractTopEntries([]*entry.Entry{leaf, standalone}, lookup)
	if len(gotSolo) != 2 || gotSolo[0].ID != leaf.ID || gotSolo[1].ID != standalone.ID {
		t.Fatalf("ContractTopEntries(solo) = %+v, want [leaf, standalone]", gotSolo)
	}
}

func TestContractTopEntriesThreeLevelChainDoesNotOverPrune(t *testing.T) {
	cLeaf := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-3lvl-leaf", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	leaf := &entry.Entry{
		ID: "synth-3lvl-leaf", Status: entry.Stable, Grain: entry.Action,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-3lvl-leaf", Day: "2026-12-01", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf}},
		Claims:   cLeaf,
	}
	leaf.Claims.SetSeen(leaf.Evidence)
	cls := &entry.Entry{ID: "synth-3lvl-class", Status: entry.Stable, Grain: entry.Class, Members: []string{leaf.ID}}
	abs := &entry.Entry{ID: "synth-3lvl-abstract", Status: entry.Stable, Grain: entry.Abstract, Members: []string{cls.ID}}
	byID := map[string]*entry.Entry{leaf.ID: leaf, cls.ID: cls, abs.ID: abs}
	lookup := func(id string) *entry.Entry { return byID[id] }

	tops := ContractTopEntries([]*entry.Entry{abs, cls, leaf}, lookup)
	gotTopIDs := make([]string, len(tops))
	for i, e := range tops {
		gotTopIDs[i] = e.ID
	}
	wantTopIDs := []string{abs.ID}
	if !reflect.DeepEqual(gotTopIDs, wantTopIDs) {
		t.Fatalf("ContractTopEntries([A,C,L]) = %v, want %v", gotTopIDs, wantTopIDs)
	}

	members := BuildContractMembers(tops, lookup, nil, nil, true)
	r := ReadClaimsMembers(members, ClaimsContext{ID: "synth-3lvl-line"})
	if len(r.Groups) != 1 || r.NoGroupReason != NoGroupNone {
		t.Fatalf("ReadClaimsMembers([A]) groups=%d reason=%q, want 1/none (must reach leaf L through C)", len(r.Groups), r.NoGroupReason)
	}
	w := FoldForWire(r, nil, "2026-12-15", false)
	if w.NoSend || w.Where.Mode != WireModeAny {
		t.Fatalf("FoldForWire([A,C,L]) = (NoSend=%v Reason=%q Where=%+v), want NoSend=false Where.Mode=any", w.NoSend, w.NoSendReason, w.Where)
	}
}

func TestDefaultCorrectionGroupIDPreservesSplitSiblingID(t *testing.T) {
	if got := DefaultCorrectionGroupID("synth-sib-ap2"); got != "synth-sib-ap2" {
		t.Fatalf("DefaultCorrectionGroupID(synth-sib-ap2) = %q, want synth-sib-ap2", got)
	}
	if got := DefaultCorrectionGroupID("  synth-sib-ap2  "); got != "synth-sib-ap2" {
		t.Fatalf("DefaultCorrectionGroupID(trimmed) = %q, want synth-sib-ap2", got)
	}
	ev := FinalizeApplicabilityLogEvent(ApplicabilityLogEvent{
		At:        "2026-12-02T00:00:00Z",
		Type:      ApplicabilityNotHere,
		Group:     DefaultCorrectionGroupID("synth-sib-ap2"),
		Dimension: CorrectionDimensionPlace,
		Place:     &Place{System: SystemPersona, Project: "project-compost"},
		By:        ApplicabilityByUser,
		Basis:     ApplicabilityBasis{Kind: BasisUserSaid, Source: entry.SrcAssistant, Ref: "chats/synth-sib", Day: "2026-12-02", N: 1},
	})
	if ev.Group != "synth-sib-ap2" {
		t.Fatalf("written event Group = %q, want synth-sib-ap2", ev.Group)
	}
	idx := NewApplicabilityCorrectionIndex([]ApplicabilityLogEvent{ev})
	gotAp2 := idx.Select("synth-sib-ap2", DefaultCorrectionGroupID)
	if len(gotAp2) != 1 || gotAp2[0].Event.ID != ev.ID {
		t.Fatalf("idx.Select(synth-sib-ap2) = %+v, want [%s]", gotAp2, ev.ID)
	}
	gotBase := idx.Select("synth-sib", DefaultCorrectionGroupID)
	if len(gotBase) != 0 {
		t.Fatalf("idx.Select(synth-sib) must not claim synth-sib-ap2 event, got %+v", gotBase)
	}
	selAp2, _ := SelectClaimsCorrections([]ApplicabilityLogEvent{ev}, "synth-sib-ap2", DefaultCorrectionGroupID)
	if len(selAp2) != 1 || selAp2[0].Event.ID != ev.ID {
		t.Fatalf("SelectClaimsCorrections(synth-sib-ap2) = %+v, want [%s]", selAp2, ev.ID)
	}
	selBase, _ := SelectClaimsCorrections([]ApplicabilityLogEvent{ev}, "synth-sib", DefaultCorrectionGroupID)
	if len(selBase) != 0 {
		t.Fatalf("SelectClaimsCorrections(synth-sib) must not claim synth-sib-ap2 event, got %+v", selBase)
	}
}

func TestReadingHasUserPartialExclusion(t *testing.T) {
	c := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-upe", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	// 1. User place partial exclusion -> true, reason=where.
	userWhere := []ClaimsCorrection{{Event: ApplicabilityCorrection{
		ID: "u-w", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
		Dimension: CorrectionDimensionPlace, DirectUser: true,
		Place: &Place{System: SystemPersona, Project: "project-compost"},
	}}}
	rWhere := ReadClaims(c, ClaimsContext{ID: "synth-upe-w", Corrections: userWhere})
	if ok, reason := ReadingHasUserPartialExclusion(rWhere, userWhere, "2026-12-15"); !ok || reason != UserPartialExclusionWhere {
		t.Fatalf("user place exclusion = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhere)
	}

	// 2. User actor partial exclusion -> true, reason=who.
	userWho := []ClaimsCorrection{{Event: ApplicabilityCorrection{
		ID: "u-a", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
		Dimension: CorrectionDimensionActor, DirectUser: true, Actor: ActorWorker,
	}}}
	rWho := ReadClaims(c, ClaimsContext{ID: "synth-upe-a", Corrections: userWho})
	if ok, reason := ReadingHasUserPartialExclusion(rWho, userWho, "2026-12-15"); !ok || reason != UserPartialExclusionWho {
		t.Fatalf("user actor exclusion = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWho)
	}

	// 3. Partial time expiry across direct groups (group 1 expired at 2026-12-10,
	// group 2 open at 2026-12-15) -> true, reason=user_partial_exclusion_when.
	cWhen := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-compost"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-upe-t1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-compost")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-garden"), Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-upe-t2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-garden")},
		},
	)
	rWhen := ReadClaims(cWhen, ClaimsContext{ID: "synth-upe-t", KnownProjects: []string{"project-compost", "project-garden"}})
	if ok, reason := ReadingHasUserPartialExclusion(rWhen, nil, "2026-12-15"); !ok || reason != UserPartialExclusionWhen {
		t.Fatalf("partial time expiry = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhen)
	}

	// 4. Reading-grade-only place restriction -> false (allowed to widen).
	readingWhere := []ClaimsCorrection{{
		Reading: true,
		Event: ApplicabilityCorrection{
			ID: "r-w", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
			Dimension: CorrectionDimensionPlace, DirectUser: false,
			Place: &Place{System: SystemPersona, Project: "project-compost"},
		},
	}}
	rReading := ReadClaims(c, ClaimsContext{ID: "synth-upe-r", Corrections: readingWhere})
	if ok, reason := ReadingHasUserPartialExclusion(rReading, readingWhere, "2026-12-15"); ok || reason != "" {
		t.Fatalf("reading-grade place exclusion = (%v, %q), want (false, empty)", ok, reason)
	}

	// 5. Reading-grade-only actor restriction -> false (allowed to widen).
	readingWho := []ClaimsCorrection{{
		Reading: true,
		Event: ApplicabilityCorrection{
			ID: "r-a", At: "2026-12-02T00:00:00Z", Type: ApplicabilityNotHere,
			Dimension: CorrectionDimensionActor, DirectUser: false, Actor: ActorWorker,
		},
	}}
	rReadingWho := ReadClaims(c, ClaimsContext{ID: "synth-upe-rw", Corrections: readingWho})
	if ok, reason := ReadingHasUserPartialExclusion(rReadingWho, readingWho, "2026-12-15"); ok || reason != "" {
		t.Fatalf("reading-grade actor exclusion = (%v, %q), want (false, empty)", ok, reason)
	}
}

func TestReadingHasUserPartialExclusionGroupGradingCases(t *testing.T) {
	// 1. Inferred group (D=false) time window causing partial expiry with empty
	// log -> reading-grade -> false (must emit normally when wire unavailable).
	cInfWhen := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-compost"), Ss: entry.ClaimStated, D: false, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "chats/synth-gg-iw1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-compost")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-garden"), Ss: entry.ClaimStated, D: false},
			unit: "chats/synth-gg-iw2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-garden")},
		},
	)
	rInfWhen := ReadClaims(cInfWhen, ClaimsContext{ID: "synth-gg-inf-when", KnownProjects: []string{"project-compost", "project-garden"}})
	if ok, reason := ReadingHasUserPartialExclusion(rInfWhen, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("inferred partial expiry = (%v, %q), want (false, empty)", ok, reason)
	}

	// 2. Birth-channel (about_me) time window differing across occasions -> user-grade -> true (when).
	cAboutWhen := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-compost"), Ss: entry.ClaimStated, B: entry.ClaimBornAboutMe, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "about/me", day: "2026-12-01", rows: []entry.ClaimCoord{{S: entry.SrcAbout, Ws: "project-compost", Ro: "user"}},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimDefaulted, B: entry.ClaimBornAboutMe},
			unit: "about/me", day: "2026-12-02", rows: []entry.ClaimCoord{{S: entry.SrcAbout, Ro: "user"}},
		},
	)
	rAboutWhen := ReadClaims(cAboutWhen, ClaimsContext{ID: "synth-gg-about-when", KnownProjects: []string{"project-compost"}})
	if ok, reason := ReadingHasUserPartialExclusion(rAboutWhen, nil, "2026-12-15"); !ok || reason != UserPartialExclusionWhen {
		t.Fatalf("about_me differing windows = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhen)
	}

	// 3. Direct group with place limit ONLY (no log exclusions, no time diffs)
	// -> false (must emit normally when wire unavailable).
	cDirectPlace := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-gg-dp", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
	})
	rDirectPlace := ReadClaims(cDirectPlace, ClaimsContext{ID: "synth-gg-dp", KnownProjects: []string{"project-greenhouse"}})
	if ok, reason := ReadingHasUserPartialExclusion(rDirectPlace, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("direct group place-only scope = (%v, %q), want (false, empty)", ok, reason)
	}

	// 4. Legacy entry (Claims=nil, Ss=legacy) with project scope -> false.
	eLegacy := &entry.Entry{
		ID: "synth-gg-legacy", Status: entry.Stable, Origin: entry.Behavior,
		Scopes: []entry.Scope{{Kind: entry.ScopeProject, Name: "project-greenhouse"}},
		Evidence: []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/synth-gg-leg", Day: "2026-12-01",
			Workspace: "project-greenhouse", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf,
		}},
	}
	rLegacy := ReadEntryClaims(eLegacy, nil, "", ClaimsContext{ID: eLegacy.ID, KnownProjects: []string{"project-greenhouse"}})
	if ok, reason := ReadingHasUserPartialExclusion(rLegacy, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("legacy project-scoped entry = (%v, %q), want (false, empty)", ok, reason)
	}

	// 5. Pure seed group limited to a project (both external and persona) ->
	// true with separate seed-scope reason "seed_limited_scope_where" (never
	// mixed into user_partial_exclusion_where).
	seedRow := entry.ClaimCoord{S: "seed"}
	cSeedExtProj := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-archive"), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
		unit: "seed/legacy-platform/synth-s1", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
	})
	rSeedExtProj := ReadClaims(cSeedExtProj, ClaimsContext{ID: "synth-gg-seed-ext", KnownProjects: []string{"project-archive"}})
	if ok, reason := ReadingHasUserPartialExclusion(rSeedExtProj, nil, "2026-12-15"); !ok || reason != "seed_limited_scope_where" {
		t.Fatalf("external project-limited pure seed = (%v, %q), want (true, %q)", ok, reason, "seed_limited_scope_where")
	}

	cSeedPersonaProj := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
		unit: "seed/persona/synth-s2", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
	})
	rSeedPersonaProj := ReadClaims(cSeedPersonaProj, ClaimsContext{ID: "synth-gg-seed-proj", KnownProjects: []string{"project-greenhouse"}})
	if ok, reason := ReadingHasUserPartialExclusion(rSeedPersonaProj, nil, "2026-12-15"); !ok || reason != "seed_limited_scope_where" {
		t.Fatalf("persona project-limited pure seed = (%v, %q), want (true, %q)", ok, reason, "seed_limited_scope_where")
	}

	// 6. Global persona confirmed seed -> false (emits normally).
	cSeedGlobal := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
		unit: "seed/persona/synth-s3", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
	})
	rSeedGlobal := ReadClaims(cSeedGlobal, ClaimsContext{ID: "synth-gg-seed-global"})
	if ok, reason := ReadingHasUserPartialExclusion(rSeedGlobal, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("global persona confirmed seed = (%v, %q), want (false, empty)", ok, reason)
	}

	// 7. Pure seed time window is reading-grade: a global seed with a second
	// global group expiring at 2026-12-10 alongside an open seed group does NOT
	// trigger user_partial_exclusion_when.
	cSeedWhen := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed, T: &entry.ClaimTime{U: "2026-12-10"}},
			unit: "seed/persona/synth-sw1", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, B: entry.ClaimBornSeedConfirmed},
			unit: "seed/persona/synth-sw2", day: "2026-12-01", rows: []entry.ClaimCoord{seedRow},
		},
	)
	rSeedWhen := ReadClaims(cSeedWhen, ClaimsContext{ID: "synth-gg-seed-when"})
	if ok, reason := ReadingHasUserPartialExclusion(rSeedWhen, nil, "2026-12-15"); ok || reason != "" {
		t.Fatalf("seed time window = (%v, %q), want (false, empty)", ok, reason)
	}
}

func TestReadingHasUserPartialExclusionWhenActiveAllAndTodoEnd(t *testing.T) {
	// 1. Two direct groups with differing windows (one open, one ending 2026-12-20):
	//    - at now=2026-12-05, ALL counting occasions are active locally -> (false, "");
	//    - at now=2026-12-25, one occasion is active and one is expired -> (true, user_partial_exclusion_when).
	cDiffActive := buildClaims(t,
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-compost"), Ss: entry.ClaimStated, D: true},
			unit: "chats/synth-wa-1", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-compost")},
		},
		obsSpec{
			key:  entry.ClaimKey{Sc: scProject("project-garden"), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{U: "2026-12-20"}},
			unit: "chats/synth-wa-2", day: "2026-12-02", rows: []entry.ClaimCoord{wsRow("project-garden")},
		},
	)
	rDiffActive := ReadClaims(cDiffActive, ClaimsContext{ID: "synth-wa-diff", KnownProjects: []string{"project-compost", "project-garden"}})
	if ok, reason := ReadingHasUserPartialExclusion(rDiffActive, nil, "2026-12-05"); ok || reason != "" {
		t.Fatalf("differing windows all currently active at 2026-12-05 = (%v, %q), want (false, empty)", ok, reason)
	}
	if ok, reason := ReadingHasUserPartialExclusion(rDiffActive, nil, "2026-12-25"); !ok || reason != UserPartialExclusionWhen {
		t.Fatalf("differing windows mixed active/expired at 2026-12-25 = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhen)
	}

	// 2. Direct group bounded by an unresolved to-do close event -> extension
	// cannot decide locally -> (true, user_partial_exclusion_when).
	cTodo := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scGlobal(), Ss: entry.ClaimStated, D: true, T: &entry.ClaimTime{Todo: "todo-synth-open-1"}},
		unit: "chats/synth-wa-todo", day: "2026-12-01", rows: []entry.ClaimCoord{mainRow()},
	})
	rTodo := ReadClaims(cTodo, ClaimsContext{ID: "synth-wa-todo"})
	if ok, reason := ReadingHasUserPartialExclusion(rTodo, nil, "2026-12-05"); !ok || reason != UserPartialExclusionWhen {
		t.Fatalf("direct unresolved to-do bound = (%v, %q), want (true, %q)", ok, reason, UserPartialExclusionWhen)
	}
}

func TestMemberCycleAndMergeChainInBuildContractMembers(t *testing.T) {
	// 1. Direct two-node cycle A <-> B terminates cleanly without stack overflow.
	nodeA := &entry.Entry{ID: "synth-cyc-a", Status: entry.Stable, Grain: entry.Abstract, Members: []string{"synth-cyc-b"}}
	nodeB := &entry.Entry{ID: "synth-cyc-b", Status: entry.Stable, Grain: entry.Class, Members: []string{"synth-cyc-a"}}
	byID := map[string]*entry.Entry{nodeA.ID: nodeA, nodeB.ID: nodeB}
	lookup := func(id string) *entry.Entry { return byID[id] }

	tops := ContractTopEntries([]*entry.Entry{nodeA, nodeB}, lookup)
	if len(tops) != 1 || tops[0].ID != nodeA.ID {
		t.Fatalf("ContractTopEntries(cycle [A,B]) = %+v, want [A]", tops)
	}
	members := BuildContractMembers(tops, lookup, nil, nil, true)
	rCyc := ReadClaimsMembers(members, ClaimsContext{ID: "synth-cyc-line"})
	if rCyc.NoGroupReason != NoGroupUnstated || len(rCyc.Groups) != 1 {
		t.Fatalf("cyclic containers without leaf: reason=%q groups=%d", rCyc.NoGroupReason, len(rCyc.Groups))
	}

	// 2. Cycle A <-> B with a live leaf under B still reads the leaf's group.
	cLeaf := buildClaims(t, obsSpec{
		key:  entry.ClaimKey{Sc: scProject("project-greenhouse"), Ss: entry.ClaimStated, D: true},
		unit: "chats/synth-cyc-leaf", day: "2026-12-01", rows: []entry.ClaimCoord{wsRow("project-greenhouse")},
	})
	leaf := &entry.Entry{
		ID: "synth-cyc-leaf", Status: entry.Stable, Grain: entry.Action,
		Evidence: []entry.Evidence{{Source: entry.SrcAssistant, Ref: "chats/synth-cyc-leaf", Day: "2026-12-01", Workspace: "project-greenhouse", SessionClass: entry.SessionDirectHuman, Role: "user", Who: entry.WhoSelf}},
		Claims:   cLeaf,
	}
	leaf.Claims.SetSeen(leaf.Evidence)
	nodeB.Members = []string{nodeA.ID, leaf.ID}
	byID[leaf.ID] = leaf
	rCycLeaf := ReadClaimsMembers(BuildContractMembers([]*entry.Entry{nodeA}, lookup, nil, nil, true), ClaimsContext{ID: "synth-cyc-leaf-line", KnownProjects: []string{"project-greenhouse"}})
	if rCycLeaf.NoGroupReason != NoGroupNone || len(rCycLeaf.Groups) != 1 {
		t.Fatalf("cyclic container with live leaf: reason=%q groups=%d, want none/1", rCycLeaf.NoGroupReason, len(rCycLeaf.Groups))
	}

	// 3. Seven-level chain preserves the 7th node in ContractTopEntries so deep
	// chains beyond claimsMemberMaxDepth are not over-pruned.
	chain := make([]*entry.Entry, 7)
	chain[6] = &entry.Entry{ID: "synth-depth-7", Status: entry.Stable, Grain: entry.Action, Claims: cLeaf, Evidence: leaf.Evidence}
	for i := 5; i >= 0; i-- {
		chain[i] = &entry.Entry{
			ID:      "synth-depth-" + string(rune('1'+i)),
			Status:  entry.Stable,
			Grain:   entry.Class,
			Members: []string{chain[i+1].ID},
		}
	}
	chainMap := map[string]*entry.Entry{}
	for _, e := range chain {
		chainMap[e.ID] = e
	}
	deepTops := ContractTopEntries(chain, func(id string) *entry.Entry { return chainMap[id] })
	if len(deepTops) != 2 || deepTops[0].ID != "synth-depth-1" || deepTops[1].ID != "synth-depth-7" {
		t.Fatalf("ContractTopEntries(7-level chain) = %+v, want [synth-depth-1, synth-depth-7]", deepTops)
	}
}

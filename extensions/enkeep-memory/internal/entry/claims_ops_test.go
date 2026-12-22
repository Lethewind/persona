package entry

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func mustObserveForTest(t *testing.T, c *Claims, raw ClaimKey, sit, exc, unit, day string, chg bool, rows []ClaimCoord) {
	t.Helper()
	obs, err := NewClaimObs(raw, sit, exc, unit, day, chg, rows)
	if err != nil {
		t.Fatalf("NewClaimObs(%s, %s): %v", unit, day, err)
	}
	if _, err := c.Observe(obs); err != nil {
		t.Fatalf("Observe(%s, %s): %v", unit, day, err)
	}
}

func TestClaimsHasUnitAndUnitsQueries(t *testing.T) {
	var nilClaims *Claims
	if nilClaims.HasUnit("chats/garden") {
		t.Fatal("nil Claims should not match any unit")
	}
	if nilClaims.HasUnitDay("chats/garden", "2026-12-01") {
		t.Fatal("nil Claims should not match any (unit, day)")
	}
	if len(nilClaims.Units()) != 0 || len(nilClaims.UnitsOnDay("2026-12-01")) != 0 {
		t.Fatal("nil Claims should return no units")
	}

	c := NewClaims()
	kGarden := ClaimKey{
		Sc: []ClaimScope{{K: ScopeProject, N: "Greenhouse"}},
		Ss: ClaimStated,
		D:  true,
	}
	kLibrary := ClaimKey{
		Sc: []ClaimScope{{K: ScopeProject, N: "ReadingRoom"}},
		Ss: ClaimStated,
		D:  true,
	}
	coordGarden := ClaimCoord{S: SrcChat, Sp: "greenhouse", Cls: string(SessionDirectHuman)}
	coordLibrary := ClaimCoord{S: SrcChat, Sp: "library", Cls: string(SessionDirectHuman)}

	mustObserveForTest(t, c, kGarden, "morning watering", "", "chats/garden-club", "2026-12-01", false, []ClaimCoord{coordGarden})
	mustObserveForTest(t, c, kGarden, "morning watering", "", "chats/garden-club", "2026-12-02", false, []ClaimCoord{coordGarden})
	mustObserveForTest(t, c, kGarden, "morning watering", "", "chats/garden-club", "2026-12-05", true, []ClaimCoord{coordGarden})
	mustObserveForTest(t, c, kLibrary, "shelf check", "", "chats/library-desk", "2026-12-02", false, []ClaimCoord{coordLibrary})
	mustObserveForTest(t, c, kLibrary, "shelf check", "", "chats/garden-club", "2026-12-06", false, []ClaimCoord{coordLibrary})

	if !c.HasUnit("chats/garden-club") || !c.HasUnit(" chats/library-desk ") {
		t.Fatal("expected existing units to match")
	}
	if c.HasUnit("chats/kitchen-notes") || c.HasUnit("") {
		t.Fatal("unexpected match for missing or empty unit")
	}

	if !c.HasUnitDay("chats/garden-club", "2026-12-01") {
		t.Fatal("expected first day of run to match")
	}
	if !c.HasUnitDay("chats/garden-club", "2026-12-02") {
		t.Fatal("expected middle day of run to match")
	}
	if !c.HasUnitDay("chats/garden-club", "2026-12-05") {
		t.Fatal("expected trailing offset day to match")
	}
	if !c.HasUnitDay("chats/garden-club", "2026-12-06T09:15:00Z") {
		t.Fatal("expected RFC3339 timestamp to truncate to calendar day")
	}
	if c.HasUnitDay("chats/garden-club", "2026-11-30") {
		t.Fatal("day before base day should not match")
	}
	if c.HasUnitDay("chats/garden-club", "2026-12-03") {
		t.Fatal("gap day inside run set should not match")
	}
	if c.HasUnitDay("chats/garden-club", "not-a-day") {
		t.Fatal("invalid day should not match")
	}

	gotUnits := c.Units()
	wantUnits := []string{"chats/garden-club", "chats/library-desk"}
	if !reflect.DeepEqual(gotUnits, wantUnits) {
		t.Fatalf("Units() = %v, want %v", gotUnits, wantUnits)
	}

	gotDay2 := c.UnitsOnDay("2026-12-02")
	wantDay2 := []string{"chats/garden-club", "chats/library-desk"}
	if !reflect.DeepEqual(gotDay2, wantDay2) {
		t.Fatalf("UnitsOnDay(2026-12-02) = %v, want %v", gotDay2, wantDay2)
	}

	gotDay6 := c.UnitsOnDay("2026-12-06")
	wantDay6 := []string{"chats/garden-club"}
	if !reflect.DeepEqual(gotDay6, wantDay6) {
		t.Fatalf("UnitsOnDay(2026-12-06) = %v, want %v", gotDay6, wantDay6)
	}

	if got := c.UnitsOnDay("2026-12-03"); len(got) != 0 {
		t.Fatalf("UnitsOnDay(2026-12-03) = %v, want empty", got)
	}
}

func TestClaimsForgetEraMixedAndPureGroups(t *testing.T) {
	c := NewClaims()
	kMixed := ClaimKey{
		Sc: []ClaimScope{{K: ScopeProject, N: "Greenhouse"}},
		Ss: ClaimStated,
		D:  true,
	}
	kHistoryOnly := ClaimKey{
		Sc: []ClaimScope{{K: ScopeProject, N: "Pantry"}},
		Ss: ClaimStated,
		D:  true,
	}
	liveCoord := ClaimCoord{S: SrcChat, Sp: "greenhouse", Cls: string(SessionDirectHuman)}
	histCoord := ClaimCoord{S: SrcChat, Sp: "greenhouse", Cls: string(SessionDirectHuman), Era: EraHistory}
	pantryHist := ClaimCoord{S: SrcChat, Sp: "pantry", Cls: string(SessionDirectHuman), Era: EraHistory}

	// Unit shares both a history sighting (with change mark on 2026-10-01) and
	// a live sighting (with change mark on 2026-12-02) inside the same group.
	mustObserveForTest(t, c, kMixed, "", "", "chats/garden-club", "2026-10-01", true, []ClaimCoord{histCoord})
	mustObserveForTest(t, c, kMixed, "", "", "chats/garden-club", "2026-10-02", false, []ClaimCoord{histCoord})
	mustObserveForTest(t, c, kMixed, "", "", "chats/garden-club", "2026-12-02", true, []ClaimCoord{liveCoord})
	// Another unit in the mixed group only has history sightings.
	mustObserveForTest(t, c, kMixed, "", "", "chats/old-shed", "2026-09-15", false, []ClaimCoord{histCoord})
	// Second group has only history sightings and must disappear completely.
	mustObserveForTest(t, c, kHistoryOnly, "", "", "chats/pantry-log", "2026-08-20", true, []ClaimCoord{pantryHist})

	changed, err := c.ForgetEra(EraHistory)
	if err != nil {
		t.Fatalf("ForgetEra: %v", err)
	}
	if !changed {
		t.Fatal("expected ForgetEra to report changed=true")
	}
	if !c.GroupsWellFormed() {
		t.Fatalf("groups not well-formed after ForgetEra: %+v", c.G)
	}
	if len(c.G) != 1 {
		t.Fatalf("expected 1 remaining group, got %d", len(c.G))
	}
	g := c.G[0]
	if len(g.P) != 1 || g.P[0].Era != "" {
		t.Fatalf("expected only live coordinate left, got %+v", g.P)
	}
	if len(g.U) != 1 || g.U[0].R != "chats/garden-club" {
		t.Fatalf("expected only chats/garden-club left, got %+v", g.U)
	}
	if g.U[0].C != "2026-12-02:0" {
		t.Fatalf("change day set must intersect with remaining days: got %q, want %q", g.U[0].C, "2026-12-02:0")
	}
	if g.Sightings() != 1 {
		t.Fatalf("Sightings() = %d, want 1", g.Sightings())
	}

	// Idempotent: second ForgetEra changes nothing and keeps identical bytes.
	before, _ := json.Marshal(c)
	changed2, err := c.ForgetEra(EraHistory)
	if err != nil {
		t.Fatalf("second ForgetEra: %v", err)
	}
	if changed2 {
		t.Fatal("expected second ForgetEra to report changed=false")
	}
	after, _ := json.Marshal(c)
	if string(before) != string(after) {
		t.Fatalf("ForgetEra not idempotent:\nbefore=%s\nafter=%s", before, after)
	}
}

func TestClaimsForgetEraLegacyDegradesAndKeepsTruncated(t *testing.T) {
	e := &Entry{
		ID:     "e-legacy-garden",
		Facet:  Interaction,
		Grain:  Class,
		Scopes: []Scope{{Kind: ScopeProject, Name: "Greenhouse"}},
		Count:  5, // 5 live sightings -> Tr = 5 - 0 = 5 when only history row is present in Evidence
		Evidence: []Evidence{
			{Source: SrcChat, Ref: "chats/old-greenhouse", Day: "2026-07-01", N: 1, Era: EraHistory},
		},
	}
	c, err := LegacyClaims(e, "")
	if err != nil {
		t.Fatalf("LegacyClaims: %v", err)
	}
	if len(c.G) != 1 || c.G[0].Tr != 5 {
		t.Fatalf("unexpected legacy group before ForgetEra: %+v", c.G)
	}

	changed, err := c.ForgetEra(EraHistory)
	if err != nil {
		t.Fatalf("ForgetEra on legacy group: %v", err)
	}
	if !changed {
		t.Fatal("expected ForgetEra to mark changed=true")
	}
	if !c.GroupsWellFormed() {
		t.Fatalf("legacy group not well-formed after ForgetEra: %+v", c.G)
	}
	if len(c.G) != 1 {
		t.Fatalf("legacy group with Tr>0 must remain, got %d groups", len(c.G))
	}
	if !c.G[0].Dg {
		t.Fatal("legacy group losing sightings to ForgetEra must set Dg=true")
	}
	if c.G[0].Tr != 5 || len(c.G[0].U) != 0 || len(c.G[0].P) != 0 {
		t.Fatalf("unexpected legacy group state: %+v", c.G[0])
	}
}

func TestClaimsForgetEraErrors(t *testing.T) {
	var nilClaims *Claims
	if changed, err := nilClaims.ForgetEra(EraHistory); changed || err != nil {
		t.Fatalf("nil ForgetEra = (%v, %v), want (false, nil)", changed, err)
	}

	c := NewClaims()
	if _, err := c.ForgetEra(""); err == nil {
		t.Fatal("expected error for empty era")
	}

	future := &Claims{V: ClaimsVersion + 1, G: []ClaimGroup{}}
	if _, err := future.ForgetEra(EraHistory); !errors.Is(err, ErrClaimsVersion) {
		t.Fatalf("expected ErrClaimsVersion, got %v", err)
	}
}

func TestClaimsForgetEraRemovesUnreferencedHistoryCoords(t *testing.T) {
	liveKey, _, err := NormalizeClaimKey(ClaimKey{
		Sc: []ClaimScope{{K: ScopeProject, N: "Greenhouse"}},
		Ss: ClaimStated,
		D:  true,
	}, "2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	emptyKey, _, err := NormalizeClaimKey(ClaimKey{
		Sc: []ClaimScope{{K: ScopeProject, N: "Pantry"}},
		Ss: ClaimStated,
		D:  true,
	}, "2026-12-01")
	if err != nil {
		t.Fatal(err)
	}

	// Group 1 has an unreferenced history coord at index 0 ahead of a referenced
	// live coord at index 1; ForgetEra must drop the orphan history coord and
	// renumber the live unit reference from 1 to 0.
	// Group 2 has only an unreferenced history coord and no units/Tr; it must be
	// dropped completely.
	c := &Claims{
		V: ClaimsVersion,
		G: []ClaimGroup{
			{
				ID: ClaimGroupID(liveKey),
				K:  liveKey,
				P: []ClaimCoord{
					{S: SrcChat, Sp: "greenhouse", Era: EraHistory},
					{S: SrcChat, Sp: "greenhouse"},
				},
				U: []ClaimUnit{
					{R: "chats/garden-club", X: []ClaimUnitCoord{{I: 1, D: "2026-12-01:0"}}},
				},
			},
			{
				ID: ClaimGroupID(emptyKey),
				K:  emptyKey,
				P: []ClaimCoord{
					{S: SrcChat, Sp: "pantry", Era: EraHistory},
				},
				U: []ClaimUnit{},
			},
		},
	}

	changed, err := c.ForgetEra(EraHistory)
	if err != nil {
		t.Fatalf("ForgetEra: %v", err)
	}
	if !changed {
		t.Fatal("expected ForgetEra to report changed=true when pruning orphan history coords")
	}
	if !c.GroupsWellFormed() {
		t.Fatalf("groups not well-formed after pruning orphan history coords: %+v", c.G)
	}
	if len(c.G) != 1 {
		t.Fatalf("expected 1 surviving group, got %d (%+v)", len(c.G), c.G)
	}
	g := c.G[0]
	if len(g.P) != 1 || g.P[0].Era != "" {
		t.Fatalf("orphan history coord survived: %+v", g.P)
	}
	if len(g.U) != 1 || len(g.U[0].X) != 1 || g.U[0].X[0].I != 0 {
		t.Fatalf("live coord index not renumbered after compaction: %+v", g.U)
	}

	// Second call is a no-op.
	if changed2, err := c.ForgetEra(EraHistory); err != nil || changed2 {
		t.Fatalf("second ForgetEra = (%v, %v), want (false, nil)", changed2, err)
	}
}

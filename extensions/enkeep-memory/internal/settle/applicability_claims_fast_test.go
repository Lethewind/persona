package settle

import (
	"crypto/sha256"
	"fmt"
	"reflect"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func makeSyntheticClaimGroupReading(idx int) ClaimGroupReading {
	return ClaimGroupReading{
		Group: entry.ClaimGroup{
			ID: fmt.Sprintf("grp-%03d", idx),
			K: entry.ClaimKey{
				Sc: []entry.ClaimScope{{K: entry.ScopeProject, N: fmt.Sprintf("project-synth-%02d", idx%7)}},
				Ss: entry.ClaimStated,
				D:  idx%2 == 0,
				B:  entry.ClaimBornAboutMe,
				R:  "user",
				To: []string{"assistant"},
				T:  &entry.ClaimTime{F: "2026-01-01", U: "2026-12-31", Todo: fmt.Sprintf("todo-%02d", idx%5), Lt: idx%3 == 0, H: "month"},
				C:  "context-tag",
			},
			SN:  []string{fmt.Sprintf("alias-%02d", idx%4)},
			Sit: fmt.Sprintf("during synthetic run %02d", idx%6),
			Exc: fmt.Sprintf("except synthetic case %02d", idx%5),
			P: []entry.ClaimCoord{{
				S:   "S1",
				RK:  "rk1",
				T:   "2026-12-01",
				Sp:  "main",
				Ws:  fmt.Sprintf("project-synth-%02d", idx%7),
				Cls: string(entry.SessionDirectHuman),
				Au:  string(entry.AuthDirectSelfStatement),
				Ro:  "user",
				Era: "live",
			}},
			U: []entry.ClaimUnit{{
				R: fmt.Sprintf("chats/synth-%03d", idx),
				X: []entry.ClaimUnitCoord{{I: 0, D: "2026-12-01"}},
				C: "2026-12-02",
			}},
			Tr: idx % 3,
			Dg: idx%4 == 0,
		},
		App: Applicability{
			ID: fmt.Sprintf("app-%03d", idx),
			Place: PlaceApplicability{
				Value:           TriLimited,
				LimitedTo:       []Place{{System: SystemPersona, Project: fmt.Sprintf("project-synth-%02d", idx%7)}},
				UsedAt:          []Place{{System: SystemPersona, Space: "main"}},
				MainRootSystems: []string{SystemPersona},
				NotApplicableAt: []Place{{System: SystemPersona, Project: "project-other"}},
				WidenedTo:       []Place{{System: SystemPersona, Space: "lab"}},
				ExcludeAll:      idx%11 == 0,
				SystemUnknown:   idx%13 == 0,
				Basis:           []string{"stated"},
			},
			Actor: ActorApplicability{
				Value:      TriLimited,
				LimitedTo:  []ActorRole{ActorMain},
				SeenAt:     []ActorRole{ActorMain},
				Excluded:   []ActorRole{ActorWorker},
				WidenedTo:  []ActorRole{ActorLeader},
				ExcludeAll: idx%17 == 0,
				Basis:      []string{"role"},
			},
			Time: TimeApplicability{
				Value:        TriLimited,
				Vt:           &entry.ValidTime{F: "2026-01-01", T: "2026-12-31", P: "day", B: "stated"},
				TodoEnd:      &TodoEndRef{TodoID: fmt.Sprintf("todo-%02d", idx%5), ResolvedAt: ""},
				RoughHorizon: "month",
				SeedExpiring: "",
				Basis:        []string{"time"},
			},
			Citations: []Citation{{
				System: SystemPersona,
				Place:  Place{System: SystemPersona, Project: fmt.Sprintf("project-synth-%02d", idx%7)},
				Day:    "2026-12-01",
				Source: "S1",
				Ref:    fmt.Sprintf("chats/synth-%03d", idx),
				N:      1,
			}},
		},
		Input: ApplicabilityInput{
			PersonFact:     idx%2 == 1,
			MainSpaceNames: []string{"main"},
		},
	}
}

func TestClaimsFoldHashesMatchCanonicalDigests(t *testing.T) {
	groups := make([]ClaimGroupReading, 0, 24)
	for i := 0; i < 24; i++ {
		groups = append(groups, makeSyntheticClaimGroupReading(i))
	}
	readings := []ClaimsReading{
		{ID: "empty", NoGroupReason: NoGroupUnstated},
		{ID: "single", Groups: groups[:1], supersede: true},
		{ID: "multi", Groups: groups, NoGroupReason: NoGroupNone, Fallback: "fb", supersede: true},
		{ID: "multi-nosup", Groups: groups, NoGroupReason: NoGroupNone, Fallback: "fb", supersede: false},
	}
	for _, r := range readings {
		got := ClaimsReadingFoldHash(r)
		want := sha256.Sum256([]byte(ClaimsReadingFoldDigest(r)))
		if got != want {
			t.Fatalf("ClaimsReadingFoldHash(%s) mismatch:\ngot:  %x\nwant: %x", r.ID, got, want)
		}
	}

	corrs := []ClaimsCorrection{
		{
			Reading: false,
			Event: ApplicabilityCorrection{
				ID:         "c-1",
				At:         "2026-12-02T00:00:00Z",
				Type:       ApplicabilityNotHere,
				Dimension:  CorrectionDimensionPlace,
				Place:      &Place{System: SystemPersona, Project: "project-synth-01"},
				DirectUser: true,
			},
		},
		{
			Reading: true,
			Event: ApplicabilityCorrection{
				ID:        "c-2",
				At:        "2026-12-03T00:00:00Z",
				Type:      ApplicabilityNotHere,
				Dimension: CorrectionDimensionActor,
				Actor:     ActorWorker,
				All:       true,
			},
		},
	}
	for _, cs := range [][]ClaimsCorrection{nil, {}, corrs[:1], corrs} {
		got := ClaimsCorrectionsHash(cs)
		want := sha256.Sum256([]byte(ClaimsCorrectionsDigest(cs)))
		if got != want {
			t.Fatalf("ClaimsCorrectionsHash(len=%d) mismatch:\ngot:  %x\nwant: %x", len(cs), got, want)
		}
	}
}

func TestDedupClaimGroupReadings_ExactOrderCollisionFallbackAndLowAlloc(t *testing.T) {
	// Build 20 distinct groups + interspersed duplicates + subtle single-field variants.
	base := make([]ClaimGroupReading, 0, 20)
	for i := 0; i < 20; i++ {
		base = append(base, makeSyntheticClaimGroupReading(i))
	}
	v1 := makeSyntheticClaimGroupReading(0)
	v1.App.Place.ExcludeAll = !v1.App.Place.ExcludeAll
	v2 := makeSyntheticClaimGroupReading(0)
	v2.Input.PersonFact = !v2.Input.PersonFact
	v3 := makeSyntheticClaimGroupReading(0)
	v3.App.Time.TodoEnd = &TodoEndRef{TodoID: "todo-00", ResolvedAt: "2026-12-10"}
	v4 := makeSyntheticClaimGroupReading(0)
	v4.Group.Exc = "different exception"

	input := make([]ClaimGroupReading, 0, 48)
	input = append(input, base[0], base[1], base[0], v1, base[2], v2, base[1], v3, v4)
	for i := 3; i < len(base); i++ {
		input = append(input, base[i], base[i%3])
	}

	// Reference string-key dedup.
	refDedup := func(gs []ClaimGroupReading) []ClaimGroupReading {
		seen := map[string]struct{}{}
		out := make([]ClaimGroupReading, 0, len(gs))
		for _, g := range gs {
			k := ClaimsReadingFoldDigest(ClaimsReading{Groups: []ClaimGroupReading{g}})
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, g)
		}
		return out
	}

	want := refDedup(input)
	got := dedupClaimGroupReadings(input)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("dedupClaimGroupReadings diverged from reference: got len=%d want len=%d", len(got), len(want))
	}

	// Small slice path (<= 8 elements).
	smallIn := []ClaimGroupReading{base[0], v1, base[0], v2, v1, base[1]}
	if gotSmall, wantSmall := dedupClaimGroupReadings(smallIn), refDedup(smallIn); !reflect.DeepEqual(gotSmall, wantSmall) {
		t.Fatalf("small dedupClaimGroupReadings diverged: got len=%d want len=%d", len(gotSmall), len(wantSmall))
	}

	// Forced hash-collision fallback: constant hash function forces every item into one bucket.
	gotColl := dedupClaimGroupReadingsWithHash(input, func(ClaimGroupReading) uint64 { return 42 })
	if !reflect.DeepEqual(gotColl, want) {
		t.Fatalf("collision fallback dedup diverged: got len=%d want len=%d", len(gotColl), len(want))
	}

	// Zero-allocation verification for hashClaimGroupReading and claimGroupReadingsEqual.
	g0 := base[0]
	g0Copy := makeSyntheticClaimGroupReading(0)
	hashAllocs := testing.AllocsPerRun(200, func() {
		_ = hashClaimGroupReading(g0)
	})
	if hashAllocs != 0 {
		t.Fatalf("hashClaimGroupReading allocs = %.1f, want 0", hashAllocs)
	}
	eqAllocs := testing.AllocsPerRun(200, func() {
		if !claimGroupReadingsEqual(g0, g0Copy) {
			t.Fatal("expected equal readings")
		}
	})
	if eqAllocs != 0 {
		t.Fatalf("claimGroupReadingsEqual allocs = %.1f, want 0", eqAllocs)
	}

	// Dedup over 48 groups must perform only O(1) container/map allocations (not per-group string builders).
	dedupAllocs := testing.AllocsPerRun(50, func() {
		out := dedupClaimGroupReadings(input)
		if len(out) != len(want) {
			t.Fatalf("dedup len=%d want %d", len(out), len(want))
		}
	})
	if dedupAllocs > 8 {
		t.Fatalf("dedupClaimGroupReadings allocs = %.1f for %d groups, want <= 8", dedupAllocs, len(input))
	}
}

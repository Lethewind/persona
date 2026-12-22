package settle

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestValidPrecision covers the half-open interval rule and the three precisions,
// including month-precision boundary semantics.
func TestValidPrecision(t *testing.T) {
	cases := []struct {
		name string
		vt   *entry.ValidTime
		at   TimePoint
		want bool
	}{
		{"nil vt always open", nil, "2026-12-05", true},
		{"open both bounds", &entry.ValidTime{P: "day"}, "2026-12-05", true},
		{"f inclusive day", &entry.ValidTime{F: "2026-12-01", P: "day"}, "2026-12-01", true},
		{"f after t", &entry.ValidTime{F: "2026-12-02", P: "day"}, "2026-12-01", false},
		{"t exclusive day equal", &entry.ValidTime{T: "2026-12-05", P: "day"}, "2026-12-05", false},
		{"t exclusive day before", &entry.ValidTime{T: "2026-12-05", P: "day"}, "2026-12-04", true},
		{"month precision boundary inside", &entry.ValidTime{F: "2025-01", T: "2026-03", P: "month", B: "stated"}, "2026-02-15", true},
		{"month precision end month excluded", &entry.ValidTime{F: "2025-01", T: "2026-03", P: "month", B: "stated"}, "2026-03-01", false},
		{"month precision start month included", &entry.ValidTime{F: "2026-03", P: "month", B: "stated"}, "2026-03-15", true},
		{"month precision before start", &entry.ValidTime{F: "2026-03", P: "month", B: "stated"}, "2026-02-28", false},
		{"year precision", &entry.ValidTime{F: "2020", T: "2025", P: "year"}, "2024-12-31", true},
		{"year precision end excluded", &entry.ValidTime{F: "2020", T: "2025", P: "year"}, "2025-01-01", false},
		{"unknown precision falls back to bound granularity", &entry.ValidTime{F: "2026-03", T: "2026-09"}, "2026-08-31", true},
		{"rfc3339-ish asof prefix", &entry.ValidTime{F: "2026-12-01", P: "day"}, "2026-12-05T08:00:00Z", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Valid(tc.vt, tc.at); got != tc.want {
				t.Fatalf("Valid(%+v, %q) = %v, want %v", tc.vt, tc.at, got, tc.want)
			}
		})
	}
}

// TestAsOfKindAgnostic verifies the kind-agnostic universality table: the same interval
// matrix is attached to every one of the six EntryKind values and AsOf must
// return identical inclusion patterns. The kind-specific lifecycle differences
// are then exercised through Succeed/CanSucceed and the natural vt.t expiry.
func TestAsOfKindAgnostic(t *testing.T) {
	// One old interval [2020-01, 2024-01) and one current interval [2024-01, open).
	makeRecords := func(k entry.EntryKind) []Record {
		return []Record{
			{ID: "g14-old-" + string(k), Slot: "self|generic", Value: "synth-old", Kind: k,
				Vt: &entry.ValidTime{F: "2020-01", T: "2024-01", P: "month", B: "stated"}},
			{ID: "g14-new-" + string(k), Slot: "self|generic", Value: "synth-new", Kind: k,
				Vt: &entry.ValidTime{F: "2024-01", P: "month", B: "stated"}},
		}
	}
	points := []string{"2019-12", "2022-06", "2024-01", "2026-12"}
	wantValues := map[string][]string{
		"2019-12": {},
		"2022-06": {"synth-old"},
		"2024-01": {"synth-new"},
		"2026-12": {"synth-new"},
	}
	for _, k := range entry.EntryKinds {
		k := k
		t.Run("asof/"+string(k), func(t *testing.T) {
			recs := makeRecords(k)
			for _, at := range points {
				view := AsOf(recs, at)
				got := make([]string, 0, len(view.Records))
				for _, r := range view.Records {
					got = append(got, r.Value)
				}
				want := wantValues[at]
				if len(got) != len(want) {
					t.Fatalf("kind=%s asOf=%s values=%v want %v", k, at, got, want)
				}
				for i := range want {
					if got[i] != want[i] {
						t.Fatalf("kind=%s asOf=%s values=%v want %v", k, at, got, want)
					}
				}
			}
		})
	}
}

// TestSucceedLifecyclePolicies verifies the six-kind lifecycle policy table:
// the same mechanical interval write is gated by each kind's policy.
func TestSucceedLifecyclePolicies(t *testing.T) {
	old := &Record{ID: "g14-old", Value: "synth-old", Kind: entry.KindState,
		Vt: &entry.ValidTime{F: "2020-01", T: "", P: "month"}}
	newPlain := &Record{ID: "g14-new", Value: "synth-new", Kind: entry.KindState,
		Vt: &entry.ValidTime{F: "2026-01", P: "month"}}
	newChg := &Record{ID: "g14-new-chg", Value: "synth-new", Kind: entry.KindTrait,
		Vt:  &entry.ValidTime{F: "2026-01", P: "month"},
		Evs: []entry.Evidence{{Chg: true}}}

	cases := []struct {
		name      string
		oldKind   entry.EntryKind
		newRec    *Record
		wantClose bool // whether old.Vt.T must become 2026-01
	}{
		{"state succession closes", entry.KindState, newPlain, true},
		{"rule succession closes", entry.KindRule, newPlain, true},
		{"relation succession closes", entry.KindRelation, newPlain, true},
		{"empty legacy kind state-like", "", newPlain, true},
		{"event never succeeded", entry.KindEvent, newPlain, false},
		{"plan not succeeded via Succeed (expires at vt.t)", entry.KindPlan, newPlain, false},
		{"trait without chg coexists", entry.KindTrait, newPlain, false},
		{"trait with chg succeeds", entry.KindTrait, newChg, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := *old
			o.Kind = tc.oldKind
			got := Succeed(&o, tc.newRec)
			if tc.wantClose {
				if got.Vt == nil || got.Vt.T != "2026-01" {
					t.Fatalf("Succeed did not write T=2026-01: %+v", got.Vt)
				}
			} else {
				if got.Vt != nil && got.Vt.T != "" {
					t.Fatalf("Succeed unexpectedly wrote T=%q for kind %s", got.Vt.T, tc.oldKind)
				}
			}
			// Input must not be mutated.
			if old.Vt.T != "" {
				t.Fatal("Succeed mutated the original record")
			}
		})
	}

	// Plan expiry and relation end are both given by the same AsOf primitive:
	// a plan with vt.t deadline and a relation with an end bound disappear
	// after the bound without any special-cased code.
	plan := Record{ID: "g14-plan", Kind: entry.KindPlan, Vt: &entry.ValidTime{F: "2026-01", T: "2026-06", P: "month"}}
	if v := AsOf([]Record{plan}, "2026-05-31"); len(v.Records) != 1 {
		t.Error("plan should be live before its deadline")
	}
	if v := AsOf([]Record{plan}, "2026-06-01"); len(v.Records) != 0 {
		t.Error("plan must expire naturally at vt.t and never resurrect")
	}
	rel := Record{ID: "g14-relation", Kind: entry.KindRelation, Vt: &entry.ValidTime{F: "2018-01", T: "2026-05", P: "month", B: "event"}}
	if v := AsOf([]Record{rel}, "2026-04-30"); len(v.Records) != 1 {
		t.Error("relation should be live before its end")
	}
	if v := AsOf([]Record{rel}, "2026-05-01"); len(v.Records) != 0 {
		t.Error("ended relation must leave AsOf at vt.t")
	}
}

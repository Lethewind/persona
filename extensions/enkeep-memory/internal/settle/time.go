package settle

import (
	"strings"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TimePoint is a caller-supplied current moment for pure settlement. It is a
// date string at one of the three locked precisions: "YYYY", "YYYY-MM" or
// "YYYY-MM-DD". The package never reads the system clock: every "now" enters
// through AsOf/TimePoint.
type TimePoint string

// Date precision ranks used for comparison. Larger = finer.
const (
	precYear  = 1
	precMonth = 2
	precDay   = 3
)

// datePrecision reports the precision of a bound string: 4 digits → year,
// YYYY-MM → month, YYYY-MM-DD → day. Unparseable/empty bounds are treated as
// the coarsest open precision.
func datePrecision(s string) int {
	s = strings.TrimSpace(s)
	switch {
	case len(s) >= 10 && s[4] == '-' && s[7] == '-':
		return precDay
	case len(s) >= 7 && s[4] == '-':
		return precMonth
	case len(s) == 4:
		return precYear
	default:
		return precYear
	}
}

// precisionRank maps entry.ValidTime.P to the internal rank; unknown/empty
// falls back to the finest precision present on the bounds themselves.
func precisionRank(p string, bounds ...string) int {
	switch strings.TrimSpace(p) {
	case entry.VTPrecDay:
		return precDay
	case entry.VTPrecMonth:
		return precMonth
	case entry.VTPrecYear:
		return precYear
	default:
		r := precYear
		for _, b := range bounds {
			if pr := datePrecision(b); pr > r {
				r = pr
			}
		}
		return r
	}
}

// truncateToPrecision normalizes a date string to the given comparison
// precision: year keeps "YYYY"; month keeps "YYYY-MM"; day keeps "YYYY-MM-DD".
// A string coarser than the target is padded to the target's first unit
// (a year bound "2026" compared at month precision means 2026-01).
func truncateToPrecision(s string, prec int) string {
	s = strings.TrimSpace(s)
	switch prec {
	case precYear:
		if len(s) >= 4 {
			return s[:4]
		}
		return s
	case precMonth:
		if len(s) >= 7 {
			return s[:7]
		}
		if len(s) == 4 {
			return s + "-01"
		}
		return s
	default: // day
		if len(s) >= 10 {
			return s[:10]
		}
		if len(s) == 7 {
			return s + "-01"
		}
		if len(s) == 4 {
			return s + "-01-01"
		}
		return s
	}
}

// compareDateKeys compares two date strings at the shared precision prec.
// It returns -1 if a < b, 0 if equal, 1 if a > b. Fixed-width zero-padded
// keys compare lexicographically.
func compareDateKeys(a, b string, prec int) int {
	ka := truncateToPrecision(a, prec)
	kb := truncateToPrecision(b, prec)
	if ka < kb {
		return -1
	}
	if ka > kb {
		return 1
	}
	return 0
}

// Valid reports whether the valid-time block vt covers t under the
// half-open interval rule: F empty or F <= t, and T empty or t < T.
// Comparison is performed at vt.P precision (day/month/year); when P is empty
// or "unknown" the finest precision carried by F/T/t is used. A nil vt means
// an open interval that is always valid (legacy/anchor records without the
// envelope block).
//
// The function is kind-agnostic: the same rule serves state, event, plan,
// rule, trait and relation with no kind-specific branch.
func Valid(vt *entry.ValidTime, t TimePoint) bool {
	if vt == nil {
		return true
	}
	ts := string(t)
	prec := precisionRank(vt.P, vt.F, vt.T, ts)
	if strings.TrimSpace(vt.F) != "" && compareDateKeys(vt.F, ts, prec) > 0 {
		return false
	}
	if strings.TrimSpace(vt.T) != "" && compareDateKeys(ts, vt.T, prec) >= 0 {
		// t < T is required; at equal precision keys the end is exclusive.
		return false
	}
	return true
}

// View is the set of records valid at one as-of time.
type View struct {
	AsOf    TimePoint `json:"as_of"`
	Records []Record  `json:"records"`
}

// AsOf returns the records whose valid-time block covers t. It is the single
// time-derived read every exit uses for "what holds now" (t = now) or
// "what held in that year" (t = a historical point). It applies the identical
// primitive to all six EntryKind values.
func AsOf(records []Record, t string) View {
	tp := TimePoint(t)
	v := View{AsOf: tp, Records: make([]Record, 0, len(records))}
	for _, r := range records {
		if Valid(r.Vt, tp) {
			v.Records = append(v.Records, r)
		}
	}
	return v
}

// recordHasChangeCue reports whether any evidence row of r carries the
// extraction's "this wording expresses a change" flag (chg).
func recordHasChangeCue(r *Record) bool {
	if r == nil {
		return false
	}
	for _, ev := range r.Evs {
		if ev.Chg {
			return true
		}
	}
	return false
}

// CanSucceed reports whether the lifecycle policy of old.Kind permits a
// same-slot interval succession by new:
//
//   - state:      a new same-slot value may succeed the old interval once the
//     fuse has passed (the fuse is evaluated by Settle);
//   - rule:       a new rule succeeds the reviewed/expiring old rule;
//   - relation:   a new relation interval succeeds the ended one;
//   - trait:      coexists unless the new wording carries chg=true;
//   - event:      never succeeded and never decayed;
//   - plan:       expires naturally at vt.t via AsOf; a new plan does not
//     overwrite the old deadline interval through Succeed.
//
// The empty kind (legacy record) is treated as state-like for the new
// settlement path.
func CanSucceed(oldKind entry.EntryKind, newRec *Record) bool {
	switch oldKind {
	case entry.KindEvent:
		return false
	case entry.KindPlan:
		return false
	case entry.KindTrait:
		return recordHasChangeCue(newRec)
	case entry.KindState, entry.KindRule, entry.KindRelation, "":
		return true
	default:
		return true
	}
}

// cloneValidTime returns a deep copy of vt (or nil).
func cloneValidTime(vt *entry.ValidTime) *entry.ValidTime {
	if vt == nil {
		return nil
	}
	cp := *vt
	return &cp
}

// Succeed is the pure interval-succession primitive: it returns a copy
// of old whose Vt.T is written to new.Vt.F — the old record is never deleted
// or mutated. When the old kind's lifecycle policy forbids succession (event,
// plan, or a trait without a change cue), the old record is returned unchanged.
// If new carries no valid-from bound, no end is written.
//
// The caller (Settle) is responsible for the fuse decision; Succeed only
// implements the mechanical, kind-policy-aware interval write.
func Succeed(old, new *Record) *Record {
	if old == nil {
		return nil
	}
	out := *old
	out.Vt = cloneValidTime(old.Vt)
	if !CanSucceed(old.Kind, new) {
		return &out
	}
	if new == nil || new.Vt == nil || strings.TrimSpace(new.Vt.F) == "" {
		return &out
	}
	if out.Vt == nil {
		out.Vt = &entry.ValidTime{}
	}
	out.Vt.T = strings.TrimSpace(new.Vt.F)
	return &out
}

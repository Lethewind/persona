package settle

import (
	"strconv"
	"strings"
)

// Cardinality is the slot's value multiplicity.
type Cardinality string

const (
	// CardinalitySingle is a one-value slot protected by the core flip fuse.
	CardinalitySingle Cardinality = "single"
	// CardinalityMulti is a set slot whose values coexist and never overwrite each other.
	CardinalityMulti Cardinality = "multi"
)

// Stability is the slot's change cadence class. Stable anchors (birth year,
// hometown, highest education, primary language) are never turned by a single
// weak claim; volatile slots track the current state.
type Stability string

const (
	StabilityStable   Stability = "stable"
	StabilityVolatile Stability = "volatile"
)

// SlotSpec is one row of the static core slot table: five
// columns — slot name, cardinality, stability, self-card projection, and the
// optional on-demand derive function name. A zero SlotSpec means "not in the
// table": a generic multi-value slot that is neither projected to the self card
// nor protected by the core single-value flip fuse.
type SlotSpec struct {
	Slot              string      `json:"slot"`
	Cardinality       Cardinality `json:"cardinality"`
	Stability         Stability   `json:"stability"`
	ProjectToSelfCard bool        `json:"project_to_self_card"`
	Derive            string      `json:"derive,omitempty"`
}

// CoreSlots is the locked initial 15-row core slot table.
// It is static contract data: changing the table only requires re-settlement
// (zero model calls). The order is the locked document order.
var CoreSlots = []SlotSpec{
	{Slot: "identity.name", Cardinality: CardinalitySingle, Stability: StabilityStable, ProjectToSelfCard: true},
	{Slot: "identity.aliases", Cardinality: CardinalityMulti, Stability: StabilityStable, ProjectToSelfCard: true},
	{Slot: "bio.birth_year", Cardinality: CardinalitySingle, Stability: StabilityStable, ProjectToSelfCard: true, Derive: DeriveAge},
	{Slot: "bio.hometown", Cardinality: CardinalitySingle, Stability: StabilityStable, ProjectToSelfCard: true},
	{Slot: "edu.highest", Cardinality: CardinalitySingle, Stability: StabilityStable, ProjectToSelfCard: true},
	{Slot: "career.employer", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: true},
	{Slot: "career.level", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: true},
	{Slot: "career.role", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: true},
	{Slot: "career.team", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: true},
	{Slot: "loc.city", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: true},
	{Slot: "lang.primary", Cardinality: CardinalitySingle, Stability: StabilityStable, ProjectToSelfCard: true},
	// Sensitive family slots may live in the table but are not projected to the self card.
	{Slot: "family.partner_status", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: false},
	{Slot: "family.dependents", Cardinality: CardinalityMulti, Stability: StabilityStable, ProjectToSelfCard: false},
	{Slot: "work.primary_project", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: true},
	{Slot: "contact.primary_channel", Cardinality: CardinalitySingle, Stability: StabilityStable, ProjectToSelfCard: true},
}

// CoreSlotNames returns the 15 locked slot names in table order.
func CoreSlotNames() []string {
	out := make([]string, len(CoreSlots))
	for i, s := range CoreSlots {
		out[i] = s.Slot
	}
	return out
}

// CoreSlot looks up a core row by its bare attribute name (e.g. "career.level").
// The fully-qualified self key "self|career.level" is accepted too and its
// namespace prefix is stripped before lookup.
func CoreSlot(name string) (SlotSpec, bool) {
	bare := StripNamespace(name)
	for _, s := range CoreSlots {
		if s.Slot == bare {
			return s, true
		}
	}
	return SlotSpec{}, false
}

// IsCore reports whether spec is one of the locked 15 core rows.
func (s SlotSpec) IsCore() bool {
	_, ok := CoreSlot(s.Slot)
	return ok
}

// IsSingle reports the single-value cardinality (the fuse-protected shape).
// A zero cardinality defaults to multi for off-table slots.
func (s SlotSpec) IsSingle() bool {
	return s.Cardinality == CardinalitySingle
}

// Derive function names declared by the slot table's Derive column. They are
// generic registry entries, never hard-coded to one attribute name.
const (
	DeriveAge    = "age"
	DeriveTenure = "tenure"
)

// DeriveFunc computes an on-demand display value from an anchor record and the
// as-of date. It is pure: no clock, no I/O.
type DeriveFunc func(current Record, asOf string) (string, bool)

// deriveRegistry is the generic on-demand derivation registry. Any slot row may
// declare one of these names in its Derive column; adding a new derivation is a
// registry addition, not a slot-name branch.
var deriveRegistry = map[string]DeriveFunc{
	DeriveAge:    deriveAge,
	DeriveTenure: deriveTenure,
}

// RegisterDerive adds or replaces a named derivation. It is intended for
// orchestration/tests that extend the registry; settlement itself never mutates
// it during a call.
func RegisterDerive(name string, fn DeriveFunc) {
	if name == "" || fn == nil {
		return
	}
	deriveRegistry[name] = fn
}

// DeriveValue evaluates the derivation declared by spec for current at asOf.
// It returns ("", false) when the spec declares no derivation, the name is
// unknown, or the anchor/date cannot produce a value.
func DeriveValue(spec SlotSpec, current Record, asOf string) (string, bool) {
	if spec.Derive == "" {
		return "", false
	}
	fn, ok := deriveRegistry[strings.TrimSpace(spec.Derive)]
	if !ok {
		return "", false
	}
	return fn(current, asOf)
}

// yearOf extracts the four-digit year prefix of a YYYY / YYYY-MM / YYYY-MM-DD
// date string.
func yearOf(date string) (int, bool) {
	date = strings.TrimSpace(date)
	if len(date) < 4 {
		return 0, false
	}
	y, err := strconv.Atoi(date[:4])
	if err != nil || y < 1000 || y > 9999 {
		return 0, false
	}
	return y, true
}

// deriveAge implements derive="age": asOf year minus the birth year stored as
// the slot's anchor value (bio.birth_year). The self card renders the anchor,
// not the derived age; no per-year records are produced.
func deriveAge(current Record, asOf string) (string, bool) {
	birth, err := strconv.Atoi(strings.TrimSpace(current.Value))
	if err != nil || birth < 1900 || birth > 2200 {
		// Also accept a full date in the value and take its year.
		if y, ok := yearOf(current.Value); ok {
			birth = y
		} else {
			return "", false
		}
	}
	now, ok := yearOf(asOf)
	if !ok {
		return "", false
	}
	age := now - birth
	if age < 0 || age > 150 {
		return "", false
	}
	return strconv.Itoa(age), true
}

// deriveTenure implements derive="tenure": asOf year minus the valid-from year
// of the employer/role interval (current.Vt.F). It works for any slot whose
// anchor is an interval start, with no attribute-name special case.
func deriveTenure(current Record, asOf string) (string, bool) {
	if current.Vt == nil {
		return "", false
	}
	from, ok := yearOf(current.Vt.F)
	if !ok {
		return "", false
	}
	now, ok := yearOf(asOf)
	if !ok {
		return "", false
	}
	tenure := now - from
	if tenure < 0 || tenure > 100 {
		return "", false
	}
	return strconv.Itoa(tenure), true
}

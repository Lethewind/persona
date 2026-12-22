package settle

import (
	"strconv"
	"testing"
)

// TestCoreSlotTableLocked15 verifies the static table matches the locked
// initial 15 core slots with the expected names, cardinalities, and
// declared derivations.
func TestCoreSlotTableLocked15(t *testing.T) {
	want := []SlotSpec{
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
		{Slot: "family.partner_status", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: false},
		{Slot: "family.dependents", Cardinality: CardinalityMulti, Stability: StabilityStable, ProjectToSelfCard: false},
		{Slot: "work.primary_project", Cardinality: CardinalitySingle, Stability: StabilityVolatile, ProjectToSelfCard: true},
		{Slot: "contact.primary_channel", Cardinality: CardinalitySingle, Stability: StabilityStable, ProjectToSelfCard: true},
	}
	if len(CoreSlots) != len(want) {
		t.Fatalf("CoreSlots length = %d, want %d", len(CoreSlots), len(want))
	}
	for i, w := range want {
		got := CoreSlots[i]
		if got != w {
			t.Errorf("row %d = %+v, want %+v", i, got, w)
		}
		if !got.IsCore() {
			t.Errorf("row %d %q not recognized as core", i, got.Slot)
		}
	}
	// The table must stay within the locked ≤20 row budget.
	if len(CoreSlots) > 20 {
		t.Fatalf("core table has %d rows, exceeds the ≤20 design cap", len(CoreSlots))
	}
	// Every row has a valid cardinality/stability and a unique name.
	names := map[string]bool{}
	for _, s := range CoreSlots {
		if names[s.Slot] {
			t.Errorf("duplicate core slot %q", s.Slot)
		}
		names[s.Slot] = true
		if s.Cardinality != CardinalitySingle && s.Cardinality != CardinalityMulti {
			t.Errorf("slot %q bad cardinality %q", s.Slot, s.Cardinality)
		}
		if s.Stability != StabilityStable && s.Stability != StabilityVolatile {
			t.Errorf("slot %q bad stability %q", s.Slot, s.Stability)
		}
	}
}

// TestSpecForSlotNamespaceAndZero verifies table lookup, self-namespace
// stripping, explicit-spec precedence and the off-table zero spec.
func TestSpecForSlotNamespaceAndZero(t *testing.T) {
	if s := SpecForSlot("self|career.level", SlotSpec{}); s.Slot != "career.level" || !s.IsSingle() {
		t.Fatalf("self-qualified core lookup = %+v", s)
	}
	if s := SpecForSlot("career.level", SlotSpec{}); s.Slot != "career.level" || !s.IsSingle() {
		t.Fatalf("bare core lookup = %+v", s)
	}
	// Other namespaces do not inherit the self core row's fuse/projection.
	s := SpecForSlot("team|career.level", SlotSpec{})
	if s.IsSingle() || s.ProjectToSelfCard {
		t.Fatalf("team namespace must get generic multi zero spec, got %+v", s)
	}
	// Off-table attribute is the zero generic multi spec.
	s = SpecForSlot("custom.some_attr", SlotSpec{})
	if s.Cardinality != CardinalityMulti || s.ProjectToSelfCard || s.Derive != "" {
		t.Fatalf("off-table spec = %+v, want generic multi non-projecting", s)
	}
	// Explicit spec wins verbatim.
	explicit := SlotSpec{Slot: "x.y", Cardinality: CardinalitySingle, ProjectToSelfCard: true}
	if got := SpecForSlot("self|career.level", explicit); got != explicit {
		t.Fatalf("explicit spec not honored: %+v", got)
	}
}

// TestCanonicalSlotKeyAndFingerprint verifies normalization stability and
// value fingerprinting: same canonical slot/value (whitespace/case/separator
// variants) hash equal; different slots or values differ.
func TestCanonicalSlotKeyAndFingerprint(t *testing.T) {
	if CanonicalSlotKey(" Self | Career.Level ") != "self|career.level" {
		t.Fatalf("canonical key = %q", CanonicalSlotKey(" Self | Career.Level "))
	}
	fp1 := Fingerprint("self|career.level", "synth-level-b")
	fp2 := Fingerprint("self | career.level", "  SYNTH-LEVEL-B ")
	if fp1 != fp2 {
		t.Fatalf("fingerprint not stable across normalization: %s vs %s", fp1, fp2)
	}
	if len(fp1) != 64 {
		t.Fatalf("fingerprint length = %d, want 64 hex sha256", len(fp1))
	}
	if Fingerprint("self|career.level", "synth-level-c") == fp1 {
		t.Error("different value produced same fingerprint")
	}
	if Fingerprint("self|career.role", "synth-level-b") == fp1 {
		t.Error("different slot produced same fingerprint")
	}
	// The fingerprint is hex and deterministic across calls.
	if Fingerprint("self|loc.city", "synth-city") != Fingerprint("self|loc.city", "synth-city") {
		t.Error("fingerprint not deterministic")
	}
}

// TestNormalizeValueAliases verifies whitespace collapse and the deterministic
// entity alias projection used before grouping/tombstone-adjacent normalization.
func TestNormalizeValueAliases(t *testing.T) {
	if got := NormalizeValue("  Acme   Corp  ", nil); got != "Acme Corp" {
		t.Fatalf("whitespace collapse = %q", got)
	}
	aliases := map[string]string{"acme": "Acme Corporation", "synth-alias": "Synth Canonical"}
	if got := NormalizeValue("acme", aliases); got != "Acme Corporation" {
		t.Fatalf("alias normalization = %q", got)
	}
	if got := NormalizeValue("Synth-Alias", aliases); got != "Synth Canonical" {
		t.Fatalf("case-insensitive alias = %q", got)
	}
	if got := NormalizeValue("unknown value", aliases); got != "unknown value" {
		t.Fatalf("unmapped value changed: %q", got)
	}
}

// TestDeriveRegistryGeneric verifies the registry dispatch is name-driven and
// extensible, with no attribute-name branch.
func TestDeriveRegistryGeneric(t *testing.T) {
	RegisterDerive("synth_double_year", func(cur Record, asOf string) (string, bool) {
		y, ok := yearOf(asOf)
		if !ok {
			return "", false
		}
		return strconv.Itoa(y * 2), true
	})
	spec := SlotSpec{Slot: "synth.slot", Derive: "synth_double_year"}
	got, ok := DeriveValue(spec, Record{}, "2026")
	if !ok || got != "4052" {
		t.Fatalf("registered derive = %q,%v want 4052", got, ok)
	}
}

package okr

import (
	"testing"
)

// TestMigrationBetweenDetectsContractFingerprintChange proves the P2 fix at the attribution boundary: count/sum
// rule changes that leave DefinitionVersion and scope identical still become a definition migration.
func TestMigrationBetweenDetectsContractFingerprintChange(t *testing.T) {
	spec := MetricSpec{ID: "latency"}
	from := Observation{ID: "obs-1", FactContractFingerprint: "fingerprint-v1"}
	to := Observation{ID: "obs-2", FactContractFingerprint: "fingerprint-v2"}

	migration := migrationBetween(spec, from, to)
	if migration == nil {
		t.Fatal("expected a migration when the contract fingerprint changes")
	}
	if migration.FromContractFingerprint != "fingerprint-v1" ||
		migration.ToContractFingerprint != "fingerprint-v2" {
		t.Fatalf("fingerprints not carried: %+v", migration)
	}
	if migration.FromObsID != "obs-1" || migration.ToObsID != "obs-2" {
		t.Fatalf("observation ids not carried: %+v", migration)
	}

	// Identical fingerprints and identical definition dimensions are not a migration.
	same := migrationBetween(spec, from, Observation{ID: "obs-3", FactContractFingerprint: "fingerprint-v1"})
	if same != nil {
		t.Fatalf("expected no migration for identical contract, got %+v", same)
	}

	// A fingerprint on only one side (legacy observation predates the field) is not a comparable migration.
	legacy := migrationBetween(spec,
		Observation{ID: "old", FactContractFingerprint: ""},
		Observation{ID: "new", FactContractFingerprint: "fingerprint-v2"})
	if legacy != nil {
		t.Fatalf("single-sided fingerprint must not manufacture a migration: %+v", legacy)
	}
}

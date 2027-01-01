package upgrade

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// A real claim travels from the sender through a candidate process that has only the published windows.
func TestHealthClaimedPreflightReachesCandidate(t *testing.T) {
	t.Parallel()
	hub, manager := db.HubMigrationTrack(), db.ManagerMigrationTrack()
	claim := candidateReceipt{db.HealthAuthorityDataGeneration, db.HealthAuthorityRollbackReceipt}
	cutover := candidateReceipt{2, "manager-cutover"}
	policy, err := ParseHubPolicy([]byte(`{"format":1}`))
	if err != nil {
		t.Fatal(err)
	}
	policy = policy.WithClientFloors(proto.MinAppBuild, proto.MinClientProtocol)
	for _, tc := range []struct {
		name string
		want []candidateReceipt
	}{
		{"claim only", []candidateReceipt{claim}},
		{"after the Manager cutover", []candidateReceipt{cutover, claim}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel() // each case migrates a database of its own
			ctx := t.Context()
			d, err := db.Open(ctx, pipelineDatabase(t), db.AllSets)
			if err != nil {
				t.Fatal(err)
			}
			defer d.Close()
			exec := func(sql string) {
				t.Helper()
				if err := d.Transaction(ctx, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, sql); return err }); err != nil {
					t.Fatal(err)
				}
			}
			ledger := func() db.MigrationLedger {
				t.Helper()
				l, err := db.ReadMigrationLedger(ctx, d)
				if err != nil {
					t.Fatal(err)
				}
				return l
			}
			// An ordinary update targets each track's live generation.
			record := func() HubSnapshot {
				t.Helper()
				l, s := ledger(), policy.NewSnapshot(10, proto.Protocol)
				for _, track := range []db.MigrationTrack{hub, manager} {
					if err := s.RecordStartup(track, l.Generation(track), l); err != nil {
						t.Fatal(err)
					}
				}
				return s
			}
			blocked := func(s HubSnapshot) bool {
				t.Helper()
				checks, err := RunHubPreflight(ctx, os.Args[0], policy, s)
				if err != nil {
					t.Fatal(err)
				}
				if len(checks) == 0 {
					return false
				}
				if len(checks) != 1 || checks[0].Code != proto.HubUpgradeCodeDatabaseIncompatible ||
					!slices.Equal(checks[0].Affected, []proto.HubUpgradeAffected{proto.HubUpgradeAffectedManagerDatabase}) {
					t.Fatalf("unexpected findings %+v", checks)
				}
				return true
			}
			// Without the exact claim the snapshot holds only the facts, with no receipts.
			requireFactsOnly := func() HubSnapshot {
				t.Helper()
				l, s, facts := ledger(), record(), policy.NewSnapshot(10, proto.Protocol)
				for _, track := range []db.MigrationTrack{hub, manager} {
					facts.RequireDatabaseStartup(track, l.Generation(track), l.CompatibilitySnapshot(track))
				}
				got, gotErr := json.Marshal(s.data)
				want, wantErr := json.Marshal(facts.data)
				if err := errors.Join(gotErr, wantErr); err != nil || string(got) != string(want) {
					t.Fatalf("unclaimed snapshot = %s, want %s (%v)", got, want, err)
				}
				return s
			}

			// The sender refuses receipts it cannot explain. A candidate given them by another sender refuses too,
			// with or without the receipts themselves.
			requireRefused := func(receipts ...candidateReceipt) {
				t.Helper()
				l, s := ledger(), policy.NewSnapshot(10, proto.Protocol)
				if err := s.RecordStartup(manager, l.Generation(manager), l); !errors.Is(err, db.ErrMigrationPrerequisite) {
					t.Fatalf("sender recorded unknown receipts: %v", err)
				}
				for _, sent := range [][]candidateReceipt{nil, receipts} {
					s := policy.NewSnapshot(10, proto.Protocol)
					for _, track := range []db.MigrationTrack{hub, manager} {
						s.RequireDatabaseStartup(track, l.Generation(track), l.CompatibilitySnapshot(track))
					}
					s.data.DatabaseLedgers.Manager.Receipts = sent
					if !blocked(s) {
						t.Fatalf("candidate accepted generation %d with receipts %+v", l.Generation(manager), sent)
					}
				}
			}

			if blocked(requireFactsOnly()) {
				t.Fatal("baseline installation rejected")
			}
			if len(tc.want) == 2 {
				exec(`INSERT INTO schema_migrations (version, name, part) VALUES (-2, 'upgrade:manager-cutover', 'upgrade:manager')`)
				requireRefused(cutover)
			}

			lease, err := d.TakeoverManagerWriterLease(ctx, "claimed-preflight-test", time.Minute)
			if err != nil || lease == nil {
				t.Fatalf("writer lease: %+v, %v", lease, err)
			}
			d.SetWriterLease(lease)
			if err := d.EnableHealthAuthority(ctx); err != nil {
				t.Fatal(err)
			}
			frozen, err := d.FreezeHealthAuthority(ctx, 1)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.ClaimHealthAuthority(ctx, db.HealthAuthorityClaim{ExpectedEpoch: frozen.Epoch,
				Target:   db.HealthAuthorityTarget{Extension: "health", StorageKey: "space", SpaceID: "space", InstallationGeneration: 1},
				Evidence: db.HealthAuthorityEvidence{Source: "confirmed"}}); err != nil {
				t.Fatal(err)
			}

			s := record()
			if blocked(s) {
				t.Fatal("claimed installation rejected as incompatible")
			}
			if got := s.data.DatabaseLedgers; !slices.Equal(got.Manager.Receipts, tc.want) || got.Hub.Receipts != nil {
				t.Fatalf("sent Manager receipts %+v and Hub receipts %+v, want %+v and none", got.Manager.Receipts, got.Hub.Receipts, tc.want)
			}
			s.data.DatabaseLedgers.Manager.Receipts[0].Unit = "forged"
			if !blocked(s) {
				t.Fatal("candidate accepted a forged receipt")
			}
			exec(`UPDATE schema_migrations SET name = 'upgrade:forged' WHERE version = -3 AND part = 'upgrade:manager'`)
			requireRefused(candidateReceipt{3, "forged"})
		})
	}
}

func TestHealthClaimedCandidateStartupIsTerminal(t *testing.T) {
	track := db.ManagerMigrationTrack()
	policy := db.CurrentCompatibility(track)
	r := HubMigrationRegistry()
	for _, receipts := range [][]candidateReceipt{
		{{Generation: 3, Unit: "health-authority-claimed"}},
		{{Generation: 2, Unit: "manager-cutover"}, {Generation: 3, Unit: "health-authority-claimed"}},
	} {
		ledger := &candidateLedger{
			MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
			Receipts:                       receipts,
		}
		if err := r.checkCandidateStartup(policy, 0, 3, ledger); err != nil {
			t.Fatalf("known Health claim %+v rejected: %v", receipts, err)
		}
	}
	for _, receipts := range [][]candidateReceipt{
		{{Generation: 3, Unit: "forged"}},
		{{Generation: 2, Unit: "unknown"}, {Generation: 3, Unit: "health-authority-claimed"}},
	} {
		ledger := &candidateLedger{
			MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
			Receipts:                       receipts,
		}
		if err := r.checkCandidateStartup(policy, 0, 3, ledger); err == nil {
			t.Fatalf("unknown receipt set %+v accepted", receipts)
		}
	}
}

func TestHealthClaimedCandidateStartupContinuesBeyondTerminalGeneration(t *testing.T) {
	track := db.ManagerMigrationTrack()
	wideWindow := db.GenerationRange{Min: db.BaselineGeneration, Max: 5}
	wide := db.CompatibilityPolicy{Track: track, Read: wideWindow, Write: wideWindow}
	emptyCatalog := func(db.MigrationTrack) []db.ControlledMigration { return nil }
	ledger := &candidateLedger{
		MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
		Receipts:                       []candidateReceipt{{Generation: 3, Unit: db.HealthAuthorityRollbackReceipt}},
	}
	receipts := []db.MigrationReceipt{{Track: track, Generation: 3, UnitID: db.HealthAuthorityRollbackReceipt}}

	t.Run("target four keeps the ordinary write window", func(t *testing.T) {
		policy := wide
		policy.Read.Max, policy.Write.Max = 3, 3
		registry := Registry{catalog: emptyCatalog}
		err := registry.checkCandidateStartup(policy, 3, 4, ledger)
		if !errors.Is(err, db.ErrUnsupportedGeneration) {
			t.Fatalf("target 4 with a generation-3 write window: got %v, want ErrUnsupportedGeneration", err)
		}
	})

	t.Run("one hop target four resolves the historical prefix", func(t *testing.T) {
		registry := Registry{units: []MigrationUnit{pipelineUnit(3, "generation-four")}, catalog: emptyCatalog}
		if err := registry.checkCandidateStartup(wide, 3, 4, ledger); err != nil {
			t.Fatalf("target 4 with its generation-3 unit rejected: %v", err)
		}
		steps, err := registry.resolveMigrationRange(wide, 3, 3, false, receipts, ledger.ClassifyAt)
		if err != nil || len(steps) != 1 {
			t.Fatalf("target 4 plan: %d steps, %v; want one step and nil", len(steps), err)
		}
	})

	t.Run("manager cutover predecessor remains valid", func(t *testing.T) {
		withCutover := &candidateLedger{
			MigrationCompatibilitySnapshot: db.MigrationCompatibilitySnapshot{Generation: 3, LatestMigration: 20261223072719},
			Receipts: []candidateReceipt{
				{Generation: 2, Unit: "manager-cutover"},
				{Generation: 3, Unit: db.HealthAuthorityRollbackReceipt},
			},
		}
		registry := Registry{units: []MigrationUnit{pipelineUnit(3, "generation-four")}, catalog: emptyCatalog}
		if err := registry.checkCandidateStartup(wide, 3, 4, withCutover); err != nil {
			t.Fatalf("Health prefix after manager cutover rejected: %v", err)
		}
	})

	t.Run("from four target five requires both later units", func(t *testing.T) {
		registry := Registry{units: []MigrationUnit{pipelineUnit(3, "generation-four")}, catalog: emptyCatalog}
		err := registry.checkCandidateStartup(wide, 4, 5, ledger)
		if !errors.Is(err, db.ErrMigrationPrerequisite) {
			t.Fatalf("missing generation-4 unit: got %v, want ErrMigrationPrerequisite", err)
		}

		registry.units = append(registry.units, pipelineUnit(4, "generation-five"))
		if err := registry.checkCandidateStartup(wide, 4, 5, ledger); err != nil {
			t.Fatalf("complete generation-3 and generation-4 chain rejected: %v", err)
		}
		steps, err := registry.resolveMigrationRange(wide, 4, 3, false, receipts, ledger.ClassifyAt)
		if err != nil || len(steps) != 2 {
			t.Fatalf("target 5 plan: %d steps, %v; want two steps and nil", len(steps), err)
		}
		if steps[0].ID() != "generation-four" || steps[1].ID() != "generation-five" {
			t.Fatalf("unexpected plan order: %q, %q", steps[0].ID(), steps[1].ID())
		}
	})
}

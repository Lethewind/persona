package upgrade

import (
	"context"
	"errors"
	"math"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func pipelineUnit(from int64, id string, required ...string) MigrationUnit {
	unexpected := func(context.Context, db.MigrationSQL) error {
		panic("planning invoked a migration callback")
	}
	return NewMigrationUnit(db.ControlledMigration{
		Track: db.ManagerMigrationTrack(), FromGeneration: from, ID: id,
		RequiredMigrations: required, Transform: unexpected, Assert: unexpected,
	}, true)
}

func TestPipelineSteps(t *testing.T) {
	track := db.ManagerMigrationTrack()
	first := pipelineUnit(1, "first")
	second := pipelineUnit(2, "second")
	third := pipelineUnit(3, "third")
	fourth := pipelineUnit(4, "fourth")
	registry := registryFromCatalog(bridgeCatalog)
	for _, unit := range []MigrationUnit{fourth, second, first, third} {
		if err := registry.RegisterMigration(unit); err != nil {
			t.Fatal(err)
		}
	}
	receipt := func(generation int64, id string) db.MigrationReceipt {
		return db.MigrationReceipt{Track: track, Generation: generation, UnitID: id}
	}
	g2, g3, g4 := receipt(2, "first"), receipt(3, "second"), receipt(4, "third")
	fresh := receipt(3, "fresh-install")
	for _, tc := range []struct {
		name     string
		receipts []db.MigrationReceipt
		target   int64
		want     []string
	}{
		{"baseline", nil, 1, nil},
		{"one hop", nil, 2, []string{"first"}},
		{"one to four", nil, 4, []string{"first", "second", "third"}},
		{"two to five", []db.MigrationReceipt{g2}, 5, []string{"second", "third", "fourth"}},
		{"already there", []db.MigrationReceipt{g2, g3, g4}, 4, nil},
		{"legacy baseline", []db.MigrationReceipt{fresh}, 4, []string{"third"}},
		{"legacy and incremental", []db.MigrationReceipt{fresh, g4}, 5, []string{"fourth"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			units, err := registry.resolveSteps(track, tc.receipts, tc.target)
			var got []string
			for _, unit := range units {
				got = append(got, unit.ID())
			}
			if err != nil || !slices.Equal(got, tc.want) {
				t.Fatalf("plan = %v, %v, want %v", got, err, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		receipts []db.MigrationReceipt
	}{
		{"only high receipt", []db.MigrationReceipt{g4}},
		{"missing middle", []db.MigrationReceipt{g2, g4}},
		{"duplicate generation", []db.MigrationReceipt{g2, g2}},
		{"conflicting generation", []db.MigrationReceipt{g2, receipt(2, "second")}},
		{"duplicate ID", []db.MigrationReceipt{g2, receipt(3, "first")}},
		{"misplaced ID", []db.MigrationReceipt{receipt(2, "second")}},
		{"unknown ID", []db.MigrationReceipt{g2, receipt(3, "forged")}},
		{"late synthetic", []db.MigrationReceipt{g2, fresh}},
		{"second synthetic", []db.MigrationReceipt{fresh, receipt(4, "fresh-install")}},
		{"gap after synthetic", []db.MigrationReceipt{fresh, receipt(5, "fourth")}},
		{"wrong ID after synthetic", []db.MigrationReceipt{fresh, receipt(4, "second")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			units, err := registry.resolveSteps(track, tc.receipts, 5)
			if !errors.Is(err, db.ErrMigrationPrerequisite) || len(units) != 0 {
				t.Fatalf("damaged history returned %d steps, %v", len(units), err)
			}
		})
	}
}

func TestPipelineRejectsInvalidChains(t *testing.T) {
	first, second, third := pipelineUnit(1, "first"), pipelineUnit(2, "second"), pipelineUnit(3, "third")
	for _, tc := range []struct {
		name  string
		units []MigrationUnit
	}{
		{"missing middle", []MigrationUnit{first, third}},
		{"unregistered target", []MigrationUnit{first, second}},
		{"duplicate generation", []MigrationUnit{first, second, third, pipelineUnit(2, "other")}},
		{"duplicate ID", []MigrationUnit{first, second, third, pipelineUnit(4, "second")}},
		{"no stopped backup", []MigrationUnit{first, NewMigrationUnit(second.migration, false), third}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Exercise conflicts even if the registry was assembled without RegisterMigration.
			registry := Registry{units: tc.units, catalog: bridgeCatalog}
			units, err := registry.resolveSteps(db.ManagerMigrationTrack(), nil, 4)
			if !errors.Is(err, db.ErrMigrationPrerequisite) || len(units) != 0 {
				t.Fatalf("invalid registry returned %d steps, %v", len(units), err)
			}
		})
	}
}

func TestPipelineCatalogIsHistoryOnly(t *testing.T) {
	hub := db.HubMigrationTrack()
	step := db.MigrationSteps(hub)[0]
	receipt := db.MigrationReceipt{Track: hub, Generation: 2, UnitID: step.ID}
	var empty Registry
	if _, err := empty.resolveSteps(hub, nil, 2); !errors.Is(err, db.ErrMigrationPrerequisite) {
		t.Fatalf("unregistered catalog step: %v", err)
	}
	if units, err := empty.resolveSteps(hub, []db.MigrationReceipt{receipt}, 2); err != nil || len(units) != 0 {
		t.Fatalf("known history returned %d steps, %v", len(units), err)
	}
	receipt.UnitID = "forged"
	if _, err := HubMigrationRegistry().resolveSteps(hub, []db.MigrationReceipt{receipt}, 2); !errors.Is(err, db.ErrMigrationPrerequisite) {
		t.Fatalf("forged Hub history: %v", err)
	}
	renamed, moved := step, step
	renamed.ID = "renamed"
	moved.FromGeneration++
	for _, conflict := range []db.ControlledMigration{renamed, moved} {
		var registry Registry
		if err := registry.RegisterMigration(NewMigrationUnit(conflict, true)); err != nil {
			t.Fatal(err)
		}
		if _, err := registry.resolveSteps(hub, nil, 1); !errors.Is(err, db.ErrMigrationPrerequisite) {
			t.Fatalf("conflicting catalog entry %+v: %v", conflict, err)
		}
	}
}

func pipelineDatabase(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	if url == base {
		t.Skip("migration history fixtures require an isolated database")
	}
	return url
}

func TestResolveFreshBootstrapReceipts(t *testing.T) {
	ctx := t.Context()
	track := db.HubMigrationTrack()
	window := db.GenerationRange{Min: 2, Max: 2}
	policy := db.CompatibilityPolicy{Track: track, Read: window, Write: window}
	d, err := db.Open(ctx, pipelineDatabase(t), db.HubSet, db.WithMigrationCompatibility(policy))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ledger, err := db.ReadMigrationLedger(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	want := []db.MigrationReceipt{{Track: track, Generation: 2, UnitID: "retire-web-bundle-reviews"}}
	if got := ledger.Receipts(track); !slices.Equal(got, want) {
		t.Fatalf("fresh receipts = %+v, want %+v", got, want)
	}
	if units, err := HubMigrationRegistry().ResolveMigrationRange(policy, 0, ledger); err != nil || len(units) != 0 {
		t.Fatalf("direct startup after bootstrap returned %d steps, %v", len(units), err)
	}
}

// Use real snapshots to exercise the same split-ledger and milestone checks as MatchMigration.
func TestResolveMigrationRange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d, err := db.Open(ctx, pipelineDatabase(t), db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	snapshot := func(change string) db.MigrationLedger {
		t.Helper()
		if change != "" {
			if err := d.Transaction(ctx, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, change)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		ledger, err := db.ReadMigrationLedger(ctx, d)
		if err != nil {
			t.Fatal(err)
		}
		return ledger
	}

	start := snapshot("")
	hub, manager := db.HubMigrationTrack(), db.ManagerMigrationTrack()
	registry := HubMigrationRegistry()
	declaration, err := PublishedHubPolicy()
	if err != nil {
		t.Fatal(err)
	}
	published, err := ParseHubPolicy(declaration)
	if err != nil {
		t.Fatal(err)
	}
	hubFrom, managerFrom := published.MigrationGenerations()
	for track, from := range map[db.MigrationTrack]int64{hub: hubFrom, manager: managerFrom} {
		if units, err := registry.ResolveMigrationRange(db.CurrentCompatibility(track), from, start); err != nil || len(units) != 0 {
			t.Fatalf("inactive %s returned %d steps, %v", track, len(units), err)
		}
	}
	registry = registryFromCatalog(bridgeCatalog)
	units, err := registry.ResolveMigrationRange(bridgeCompatibility(hub), 1, start)
	if err != nil || len(units) != 1 || units[0].ID() != db.MigrationSteps(hub)[0].ID {
		t.Fatalf("Hub 1 to 2 returned %v, %v", units, err)
	}

	const milestone = "0428_manager_moved.sql"
	for _, unit := range []MigrationUnit{
		pipelineUnit(1, "first", milestone),
		pipelineUnit(2, "second", "0420_sent_as_user.sql"),
		pipelineUnit(3, "third"),
	} {
		if err := registry.RegisterMigration(unit); err != nil {
			t.Fatal(err)
		}
	}
	noFirst := snapshot(`DELETE FROM schema_migrations WHERE part='manager' AND version=428`)
	noSecond := snapshot(`INSERT INTO schema_migrations(version,name,part) VALUES (428,'0428_manager_moved.sql','manager');
		DELETE FROM schema_migrations WHERE part='manager' AND version=420`)
	if _, ok := registry.MatchMigration(manager, noFirst); ok {
		t.Fatal("matched without the first milestone")
	}
	if first, ok := registry.MatchMigration(manager, noSecond); !ok || first.ID() != "first" {
		t.Fatal("a later milestone affected single-hop matching")
	}
	g3 := snapshot(`INSERT INTO schema_migrations(version,name,part) VALUES
		(420,'0420_sent_as_user.sql','manager'), (-3,'upgrade:second','upgrade:manager'), (-2,'upgrade:first','upgrade:manager')`)
	damaged := snapshot(`DELETE FROM schema_migrations WHERE part='upgrade:manager' AND version=-2`)
	legacy := snapshot(`UPDATE schema_migrations SET name='upgrade:fresh-install' WHERE part='upgrade:manager' AND version=-3`)
	noOrdinary := snapshot(`DELETE FROM schema_migrations WHERE part='manager'`)

	for _, tc := range []struct {
		name           string
		ledger         db.MigrationLedger
		from, min, max int64
		want           int
		wantErr        error
	}{
		{"inactive below floor", start, 0, 2, 4, 0, db.ErrUnsupportedGeneration},
		{"inactive writable", start, 0, 1, 4, 0, nil},
		{"active only final writable", start, 3, 4, 4, 3, nil},
		{"target below floor", start, 2, 4, 4, 0, db.ErrUnsupportedGeneration},
		{"target above ceiling", start, 3, 1, 3, 0, db.ErrUnsupportedGeneration},
		{"at target", g3, 2, 3, 3, 0, nil},
		{"past target", g3, 1, 3, 3, 0, nil},
		{"past target too new", g3, 1, 1, 2, 0, db.ErrUnsupportedGeneration},
		{"inactive too new", g3, 0, 1, 2, 0, db.ErrUnsupportedGeneration},
		{"negative declaration", start, -1, 1, 4, 0, db.ErrMigrationPrerequisite},
		{"overflow", start, math.MaxInt64, 1, 4, 0, db.ErrMigrationPrerequisite},
		{"missing first milestone", noFirst, 1, 1, 2, 0, db.ErrMigrationPrerequisite},
		{"missing entry milestone for chain", noFirst, 3, 1, 4, 0, db.ErrMigrationPrerequisite},
		{"missing later milestone", noSecond, 3, 1, 4, 0, db.ErrMigrationPrerequisite},
		{"later milestone not needed", noSecond, 1, 1, 4, 1, nil},
		{"inactive damaged", damaged, 0, 1, 4, 0, db.ErrMigrationPrerequisite},
		{"at target damaged", damaged, 2, 1, 4, 0, db.ErrMigrationPrerequisite},
		{"before target damaged", damaged, 3, 1, 4, 0, db.ErrMigrationPrerequisite},
		{"legacy bootstrap", legacy, 3, 1, 4, 1, nil},
		{"no ordinary history", noOrdinary, 3, 1, 4, 0, db.ErrMigrationPrerequisite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			window := db.GenerationRange{Min: tc.min, Max: tc.max}
			policy := db.CompatibilityPolicy{Track: manager, Read: window, Write: window}
			units, err := registry.ResolveMigrationRange(policy, tc.from, tc.ledger)
			if !errors.Is(err, tc.wantErr) || len(units) != tc.want {
				t.Fatalf("got %d steps, %v, want %d, %v", len(units), err, tc.want, tc.wantErr)
			}
		})
	}
	policy := bridgeCompatibility(manager)
	policy.RequiredMigrations = []string{milestone}
	if _, err := registry.ResolveMigrationRange(policy, 0, noFirst); !errors.Is(err, db.ErrUnsupportedGeneration) || !strings.Contains(err.Error(), milestone) {
		t.Fatalf("startup without %s: %v", milestone, err)
	}
}

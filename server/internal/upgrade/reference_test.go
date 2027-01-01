package upgrade_test

import (
	"context"
	"errors"
	"net/url"
	"os"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/upgrade"
)

func TestReferenceEmptyRegistry(t *testing.T) {
	var registry upgrade.Registry
	var ledger db.MigrationLedger
	track := db.HubMigrationTrack()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if results, err := registry.RunChecks(ctx); len(results) != 0 || err != nil {
		t.Fatalf("empty checks = %v, %v", results, err)
	}
	if _, found := registry.MatchMigration(track, ledger); found {
		t.Fatal("empty registry selected a migration")
	}
	if allocations := testing.AllocsPerRun(100, func() {
		_, _ = registry.RunChecks(ctx)
		_, _ = registry.MatchMigration(track, ledger)
	}); allocations != 0 {
		t.Fatalf("empty registry allocated %g times", allocations)
	}
}

func TestReferenceCheckOnly(t *testing.T) {
	var registry upgrade.Registry
	registry.RegisterCheck(upgrade.CheckFunc(func(context.Context) ([]upgrade.CheckResult, error) {
		return []upgrade.CheckResult{
			upgrade.NewCheckResult(upgrade.DBCategory(), upgrade.Blocking(), "db.generation", []string{"manager"}, "Use a compatible database backup."),
			upgrade.NewCheckResult(upgrade.ExtensionCategory(), upgrade.Warning(), "extension.version", []string{"sample-extension"}, "Update the extension."),
		}, nil
	}))
	registry.RegisterCheck(upgrade.CheckFunc(func(context.Context) ([]upgrade.CheckResult, error) {
		return []upgrade.CheckResult{
			upgrade.NewCheckResult(upgrade.ClientCategory(), upgrade.Info(), "client.update", []string{"mobile"}, "Check for an app update."),
			upgrade.NewCheckResult(upgrade.APIMCPCategory(), upgrade.Warning(), "api_mcp.retirement", []string{"sample-tool"}, "Switch to the current tool."),
			upgrade.NewCheckResult(upgrade.ConfigCategory(), upgrade.Blocking(), "config.required", []string{"storage"}, "Review your storage settings."),
		}, nil
	}))

	type finding struct {
		category, severity, code string
		affected                 []string
		nextStep                 string
	}
	want := []finding{
		{"db", "blocking", "db.generation", []string{"manager"}, "Use a compatible database backup."},
		{"extension", "warning", "extension.version", []string{"sample-extension"}, "Update the extension."},
		{"client", "info", "client.update", []string{"mobile"}, "Check for an app update."},
		{"api_mcp", "warning", "api_mcp.retirement", []string{"sample-tool"}, "Switch to the current tool."},
		{"config", "blocking", "config.required", []string{"storage"}, "Review your storage settings."},
	}
	results, err := registry.RunChecks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var got []finding
	for _, r := range results {
		got = append(got, finding{r.Category().String(), r.Severity().String(), r.Code(), r.Affected(), r.NextStep()})
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("checks = %+v\nwant     %+v", got, want)
	}
	if _, found := registry.MatchMigration(db.ManagerMigrationTrack(), db.MigrationLedger{}); found {
		t.Fatal("check-only registry selected a migration")
	}
}

func TestReferenceControlledMigration(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	defer drop()
	if dsn == base {
		t.Skip("the controlled migration fixture requires its own disposable database")
	}
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `CREATE TABLE upgrade_example_entries (id int PRIMARY KEY, body text);
			INSERT INTO upgrade_example_entries VALUES (1, 'first')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	track := db.ManagerMigrationTrack()
	var transforms atomic.Int32
	asserted := make(chan struct{})
	commit := make(chan struct{})
	releaseCommit := sync.OnceFunc(func() { close(commit) })
	assertionFailed := errors.New("expected two migrated entries")
	unit := upgrade.NewMigrationUnit(db.ControlledMigration{
		Track: track, ID: "split-example-entries", FromGeneration: db.BaselineGeneration,
		RequiredMigrations: []string{"0428_manager_moved.sql"},
		Transform: func(ctx context.Context, sql db.MigrationSQL) error {
			transforms.Add(1)
			_, err := sql.Exec(ctx, `CREATE TABLE upgrade_example_messages (id int PRIMARY KEY, body text);
				INSERT INTO upgrade_example_messages SELECT * FROM upgrade_example_entries;
				DROP TABLE upgrade_example_entries`)
			return err
		},
		Assert: func(ctx context.Context, sql db.MigrationSQL) error {
			var count int
			if err := sql.QueryRow(ctx, `SELECT count(*) FROM upgrade_example_messages`).Scan(&count); err != nil {
				return err
			}
			if count != 2 {
				return assertionFailed
			}
			close(asserted)
			select {
			case <-commit:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}, true)
	var registry upgrade.Registry
	if err := registry.RegisterMigration(unit); err != nil {
		t.Fatal(err)
	}
	ordinary, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	ordinary.Close()
	if transforms.Load() != 0 {
		t.Fatal("ordinary Open ran the controlled migration")
	}

	ledger, err := db.ReadMigrationLedger(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if _, found := registry.MatchMigration(db.HubMigrationTrack(), ledger); found {
		t.Fatal("manager unit matched the hub track")
	}
	selected, found := registry.MatchMigration(track, ledger)
	if !found || selected.ID() != unit.ID() || !selected.RequiresStoppedBackup() {
		t.Fatal("the registered unit did not match its source generation")
	}
	if _, err := selected.Apply(ctx, database, upgrade.MigrationPermission{}); !errors.Is(err, upgrade.ErrMigrationPermission) {
		t.Fatalf("apply without unit permission = %v", err)
	}
	if _, err := selected.Apply(ctx, database, upgrade.AuthorizeMigration(database, selected, false)); !errors.Is(err, upgrade.ErrMigrationPermission) {
		t.Fatalf("apply before writer stop and backup = %v", err)
	}
	if transforms.Load() != 0 {
		t.Fatal("permission denial reached the transform")
	}

	// Supply the installer's authorization to exercise the database transaction on this disposable database.
	permission := upgrade.AuthorizeMigration(database, selected, true)
	if _, err := selected.Apply(ctx, database, permission); !errors.Is(err, assertionFailed) {
		t.Fatalf("first apply = %v, want assertion failure", err)
	}
	var original, transformed bool
	if err := database.QueryRow(ctx, `SELECT EXISTS (SELECT FROM upgrade_example_entries WHERE id = 1 AND body = 'first'),
		to_regclass('upgrade_example_messages') IS NOT NULL`).Scan(&original, &transformed); err != nil || !original || transformed {
		t.Fatalf("after rollback: original row = %t, transformed table = %t, error = %v", original, transformed, err)
	}
	ledger, err = db.ReadMigrationLedger(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if _, committed := ledger.Receipt(track, unit.ID()); committed || ledger.Generation(track) != db.BaselineGeneration {
		t.Fatal("the assertion failure left a receipt or generation change")
	}
	if err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO upgrade_example_entries VALUES (2, 'second')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// An independent pool represents a second installer, even with a stronger server-side default isolation.
	secondURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	params := secondURL.Query()
	params.Set("default_transaction_isolation", "repeatable read")
	secondURL.RawQuery = params.Encode()
	second, err := db.Attach(ctx, secondURL.String(), db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	defer releaseCommit()
	if _, err := selected.Apply(ctx, second, permission); !errors.Is(err, upgrade.ErrMigrationPermission) {
		t.Fatalf("apply with permission for another database handle = %v", err)
	}
	type attempt struct {
		receipt db.MigrationReceipt
		err     error
	}
	results := make(chan attempt, 2)
	apply := func(d *db.DB) {
		r, err := selected.Apply(ctx, d, upgrade.AuthorizeMigration(d, selected, true))
		results <- attempt{r, err}
	}
	go apply(database)
	select {
	case <-asserted:
	case got := <-results:
		t.Fatalf("apply returned before its assertion: %+v", got)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go apply(second)
	waitForMigrationLock(t, ctx, database, second)
	releaseCommit()
	want := db.MigrationReceipt{Track: track, UnitID: unit.ID(), Generation: 2}
	for range 2 {
		if got := <-results; got.err != nil || got.receipt != want {
			t.Errorf("apply = %+v, %v. Want %+v", got.receipt, got.err, want)
		}
	}
	var receipts int
	if err := database.QueryRow(ctx, `SELECT count(*) FROM schema_migrations WHERE part = 'upgrade:manager'`).Scan(&receipts); err != nil || receipts != 1 || transforms.Load() != 2 {
		t.Fatalf("committed receipts = %d, total transforms = %d, error = %v", receipts, transforms.Load(), err)
	}
	var messages int
	var oldTableDropped bool
	if err := database.QueryRow(ctx, `SELECT count(*), to_regclass('upgrade_example_entries') IS NULL
		FROM upgrade_example_messages`).Scan(&messages, &oldTableDropped); err != nil || messages != 2 || !oldTableDropped {
		t.Fatalf("committed rows = %d, old table dropped = %t, error = %v", messages, oldTableDropped, err)
	}
	ledger, err = db.ReadMigrationLedger(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	if got, committed := ledger.Receipt(track, unit.ID()); !committed || got != want {
		t.Fatalf("durable receipt = %+v, found = %v", got, committed)
	}
	if _, found := registry.MatchMigration(track, ledger); found {
		t.Fatal("applied unit matched its old generation")
	}

	old := db.CurrentCompatibility(track)
	verdict, err := ledger.Classify(old)
	if err != nil || verdict.Status.String() != "too_new" || verdict.Readable || verdict.Writable {
		t.Fatalf("old build compatibility = %+v, %v", verdict, err)
	}
	current := db.CompatibilityPolicy{Track: track, Read: db.GenerationRange{Min: 1, Max: 2}, Write: db.GenerationRange{Min: 2, Max: 2}}
	verdict, err = ledger.Classify(current)
	if err != nil || !verdict.Readable || !verdict.Writable {
		t.Fatalf("new build compatibility = %+v, %v", verdict, err)
	}
	if d, err := db.Open(ctx, dsn, db.ManagerSet); !errors.Is(err, db.ErrUnsupportedGeneration) {
		if d != nil {
			d.Close()
		}
		t.Fatalf("old build opened the new generation: %v", err)
	}
}

func waitForMigrationLock(t *testing.T, ctx context.Context, reader, waiter *db.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	poll := time.NewTicker(10 * time.Millisecond)
	defer poll.Stop()
	for {
		var waiting bool
		if err := reader.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity
			WHERE pid = ANY($1) AND wait_event = 'advisory')`, waiter.BackendPIDs()).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		select {
		case <-poll.C:
		case <-ctx.Done():
			t.Fatal("the second installer never reached the migration lock")
		}
	}
}

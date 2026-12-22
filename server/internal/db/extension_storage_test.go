package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/extension"
)

func storageFixture(t *testing.T, d *DB, id string) (extension.Record, extension.StorageScope) {
	t.Helper()
	return StorageFixtureAt(t, d, id, time.Now().UTC())
}

// StorageFixtureAt installs a fixture with a specified installation epoch.
func StorageFixtureAt(t *testing.T, d *DB, id string, at time.Time) (extension.Record, extension.StorageScope) {
	t.Helper()
	grant := &extension.StoragePermission{Patterns: []string{"state/*", "queue/*", "media/*"}, Queues: true, Blobs: true}
	r := extension.Record{ID: id, Source: extension.SourceInstalled, Origin: "market:example/" + id, MarketKey: "fixture-key", Version: "1.0.0", Manifest: json.RawMessage(`{"id":"` + id + `"}`), Granted: extension.Permissions{Storage: grant}, Enabled: true, InstalledAt: at, UpdatedAt: at}
	r.NewInstallation = true
	if err := d.PrepareExtensionReinstall(t.Context(), &r); err != nil {
		t.Fatal(err)
	}
	if err := d.PutExtension(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	return r, extension.StorageScope{Plugin: id, PublicID: id, InstalledAt: at, UpdatedAt: at, Run: "fixture-run", Granted: grant, Start: true}
}
func fixtureInitial() json.RawMessage { return json.RawMessage(`{"value":""}`) }
func fixtureStorageUpdate(value string) StorageUpdate {
	return func(data json.RawMessage, previous string) (json.RawMessage, any, bool, error) {
		var old map[string]string
		if json.Unmarshal(data, &old) != nil {
			return nil, nil, false, errors.New("invalid fixture state")
		}
		if value == "read" {
			return data, old["value"], false, nil
		}
		out, _ := json.Marshal(map[string]string{"value": value})
		return out, value, true, nil
	}
}
func fixtureStorageIncrement(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
	var value map[string]string
	if err := json.Unmarshal(data, &value); err != nil {
		return nil, nil, false, err
	}
	var n int
	if _, err := fmt.Sscan(value["value"], &n); err != nil {
		return nil, nil, false, err
	}
	next, _ := json.Marshal(map[string]string{"value": fmt.Sprint(n + 1)})
	return next, n + 1, true, nil
}
func cleanupStorageFixture(t *testing.T, d *DB, ids ...string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, id := range ids {
			_, _ = d.pool.Exec(ctx, `DELETE FROM extension_retained_settings WHERE extension_key=$1`, id)
			_, _ = d.pool.Exec(ctx, `DELETE FROM extension_storage_spaces WHERE extension_key=$1`, id)
			_, _ = d.pool.Exec(ctx, `DELETE FROM plugins WHERE id=$1`, id)
		}
	})
}

func TestExtensionStorageRealCommitRollbackAndRunFence(t *testing.T) {
	d := open(t)
	row, scope := storageFixture(t, d, "fixture-store-db")
	cleanupStorageFixture(t, d, row.ID)
	ctx := t.Context()
	if value, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("committed")); err != nil || value != "committed" {
		t.Fatal(value, err)
	}
	scope.Start = false
	failed := errors.New("fixture transaction refused")
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), func(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
		return json.RawMessage(`{"value":"lost"}`), nil, true, failed
	}); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if value, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("read")); err != nil || value != "committed" {
		t.Fatal("failed mutation partially committed", value, err)
	}
	old := scope
	scope.Run = "replacement-run"
	scope.Start = true
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExtensionStorage(ctx, old, fixtureInitial(), fixtureStorageUpdate("stale-write")); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatal("retired run rebound its own capability", err)
	}
	for name, change := range map[string]func(*extension.StorageScope){
		"epoch":     func(s *extension.StorageScope) { s.InstalledAt = s.InstalledAt.Add(time.Second) },
		"public ID": func(s *extension.StorageScope) { s.PublicID = "other" },
		"revision":  func(s *extension.StorageScope) { s.UpdatedAt = s.UpdatedAt.Add(time.Second) },
		"grant":     func(s *extension.StorageScope) { s.Granted = &extension.StoragePermission{Keys: []string{"private"}} },
	} {
		t.Run(name, func(t *testing.T) {
			wrong := scope
			change(&wrong)
			if _, err := d.ExtensionStorage(ctx, wrong, fixtureInitial(), fixtureStorageUpdate("forged")); err == nil {
				t.Fatal("wrong scope admitted")
			}
		})
	}
	if _, err := d.pool.Exec(ctx, `UPDATE plugins SET enabled=false WHERE id=$1`, row.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("disabled")); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatal("disabled installation wrote state", err)
	}
}

func TestStorageKeepDataRequiresAuthenticatedExplicitRestore(t *testing.T) {
	d := open(t)
	row, scope := storageFixture(t, d, "fixture-retained-store")
	cleanupStorageFixture(t, d, row.ID)
	ctx := t.Context()
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("retained-business")); err != nil {
		t.Fatal(err)
	}
	if err := d.PutExtensionSecret(ctx, row.ID, "fixture-key", "fixture-ciphertext"); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM plugin_secrets WHERE plugin=$1`, row.ID).Scan(&count); err != nil || count != 0 {
		t.Fatal("credential retained with business state", err)
	}
	var retainedID string
	if err := d.pool.QueryRow(ctx, `SELECT id FROM extension_storage_spaces WHERE retained AND extension_key=$1`, row.ID).Scan(&retainedID); err != nil {
		t.Fatal(err)
	}
	newRow, newScope := storageFixture(t, d, row.ID)
	if newRow.InstalledAt.Equal(row.InstalledAt) {
		t.Fatal("fixture failed to create a new epoch")
	}
	if value, err := d.ExtensionStorage(ctx, newScope, fixtureInitial(), fixtureStorageUpdate("read")); err != nil || value != "" {
		t.Fatal("same-ID reinstall automatically obtained old data", value, err)
	}
	requestID, fingerprint := "fixture-restore-request", "fixture-exact-fingerprint"
	if err := d.RestoreExtensionStorage(ctx, newScope, retainedID, requestID, fingerprint, fixtureInitial(), fixtureStorageUpdate("read")); !errors.Is(err, extension.ErrStorageDenied) {
		t.Fatal("unauthenticated restore admitted", err)
	}
	newScope.Owner = true
	rows, err := d.RetainedExtensionStorage(ctx, newScope)
	if err != nil || len(rows) != 1 || rows[0].ID != retainedID {
		t.Fatal(rows, err)
	}
	const replaceProvider = `UPDATE plugins SET market_key=$2,origin=$3,version=$4 WHERE id=$1`
	for _, change := range []struct{ key, origin, version string }{
		{"replacement", newRow.Origin, newRow.Version},
		{newRow.MarketKey, "market:other/fixture-retained-store", newRow.Version},
		{newRow.MarketKey, newRow.Origin, "2.0.0"},
	} {
		if _, err := d.pool.Exec(ctx, replaceProvider, row.ID, change.key, change.origin, change.version); err != nil {
			t.Fatal(err)
		}
		if err := d.RestoreExtensionStorage(ctx, newScope, retainedID, requestID, fingerprint, fixtureInitial(), fixtureStorageUpdate("read")); !errors.Is(err, extension.ErrStorageScope) {
			t.Fatalf("restored despite %+v: %v", change, err)
		}
	}
	if _, err := d.pool.Exec(ctx, replaceProvider, row.ID, newRow.MarketKey, newRow.Origin, newRow.Version); err != nil {
		t.Fatal(err)
	}
	if err := d.RestoreExtensionStorage(ctx, newScope, retainedID, requestID, fingerprint, fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatal(err)
	}
	if err := d.RestoreExtensionStorage(ctx, newScope, retainedID, requestID, fingerprint, fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatal("lost restore response not replayable", err)
	}
	if err := d.RestoreExtensionStorage(ctx, newScope, retainedID, "changed-request", fingerprint, fixtureInitial(), fixtureStorageUpdate("read")); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatal("changed restore replay admitted", err)
	}
	newScope.Owner = false
	newScope.Start = true
	if value, err := d.ExtensionStorage(ctx, newScope, fixtureInitial(), fixtureStorageUpdate("read")); err != nil || value != "retained-business" {
		t.Fatal("explicit restore lost business data", value, err)
	}
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_storage_spaces(id,extension_key,retained,state) VALUES('fixture-extra-retained-opaque', $1,true,'{"value":"other retained"}')`, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, newRow, false); err != nil {
		t.Fatal(err)
	}
	if err := d.pool.QueryRow(ctx, `SELECT count(*) FROM extension_storage_spaces WHERE extension_key=$1`, row.ID).Scan(&count); err != nil || count != 0 {
		t.Fatal("keep_data=0 left business records", count, err)
	}
}

func TestStorageLegacyRetentionRequiresExplicitOwnerRestore(t *testing.T) {
	database := open(t)
	ctx := t.Context()
	const id = "fixture-legacy-retained"
	const source = "fixture-legacy-retained-space"
	cleanupStorageFixture(t, database, id)
	if _, err := database.pool.Exec(ctx, `INSERT INTO extension_storage_spaces(id,extension_key,retained,retired_at,state)
		VALUES($1,$2,true,now(),'{"value":"before upgrade"}')`, source, id); err != nil {
		t.Fatal(err)
	}
	_, scope := storageFixture(t, database, id)
	read := func(want string) {
		t.Helper()
		if value, err := database.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("read")); err != nil || value != want {
			t.Fatalf("expected %q, got %v: %v", want, value, err)
		}
	}
	restore := func() error {
		return database.RestoreExtensionStorage(ctx, scope, source, "legacy-request", "legacy-fingerprint", fixtureInitial(), fixtureStorageUpdate("read"))
	}
	read("")
	if err := restore(); !errors.Is(err, extension.ErrStorageDenied) {
		t.Fatal("non-owner restored legacy data", err)
	}
	scope.Owner = true
	if err := restore(); err != nil {
		t.Fatal("owner cannot recover pre-upgrade data", err)
	}
	scope.Owner = false
	read("before upgrade")
	if _, err := database.pool.Exec(ctx, `UPDATE extension_storage_spaces SET plugin=NULL,installed_at=NULL,retained=true,
		retired_at=now(),retained_provider='',retained_version='1.0.0' WHERE id=$1`, source); err != nil {
		t.Fatal(err)
	}
	scope.Owner = true
	if err := restore(); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatal("unverifiable new provider treated as legacy", err)
	}
}

func TestStorageReinstallClaimsOnlyTheReviewedRetention(t *testing.T) {
	database := open(t)
	ctx := t.Context()
	row, _ := storageFixture(t, database, "fixture-retained-cas")
	cleanupStorageFixture(t, database, row.ID)
	if err := database.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	candidate := row
	candidate.InstalledAt = row.InstalledAt.Add(time.Second)
	if err := database.PutExtension(ctx, candidate); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("unreviewed retention: %v", err)
	}
	candidate.MarketKey = "different"
	if err := database.PrepareExtensionReinstall(ctx, &candidate); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("changed signing key: %v", err)
	}
	candidate.MarketKey, candidate.Version = row.MarketKey, "1.1.0"
	if err := database.PrepareExtensionReinstall(ctx, &candidate); err != nil {
		t.Fatal(err)
	}
	replacement, _ := StorageFixtureAt(t, database, row.ID, row.InstalledAt.Add(2*time.Second))
	if err := database.DeleteExtensionRecordRetainingData(ctx, replacement, true); err != nil {
		t.Fatal(err)
	}
	if err := database.PutExtension(ctx, candidate); !errors.Is(err, extension.ErrIdentity) {
		t.Fatalf("stale retention: %v", err)
	}
	if err := database.PrepareExtensionReinstall(ctx, &candidate); err != nil {
		t.Fatal(err)
	}
	if err := database.PutExtension(ctx, candidate); err != nil {
		t.Fatal(err)
	}
}

func TestStorageRestoreCannotOverwriteNewDataOrCrossInstallations(t *testing.T) {
	d := open(t)
	row, scope := storageFixture(t, d, "fixture-restore-original")
	cleanupStorageFixture(t, d, row.ID, "fixture-restore-other")
	ctx := t.Context()
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("old")); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := d.pool.QueryRow(ctx, `SELECT id FROM extension_storage_spaces WHERE retained AND extension_key=$1`, row.ID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	_, other := storageFixture(t, d, "fixture-restore-other")
	other.Owner = true
	if err := d.RestoreExtensionStorage(ctx, other, id, "fixture-request", "fixture-fingerprint", fixtureInitial(), fixtureStorageUpdate("read")); err == nil {
		t.Fatal("other installation stole retained data")
	}
	_, fresh := storageFixture(t, d, row.ID)
	fresh.Owner = true
	if _, err := d.ExtensionStorage(ctx, fresh, fixtureInitial(), fixtureStorageUpdate("new-business")); err != nil {
		t.Fatal(err)
	}
	if err := d.RestoreExtensionStorage(ctx, fresh, id, "fixture-request", "fixture-fingerprint", fixtureInitial(), fixtureStorageUpdate("read")); err == nil {
		t.Fatal("restore overwrote newly created business state")
	}
}

func TestStorageConcurrentTransformsSerializeAcrossPools(t *testing.T) {
	d := open(t)
	row, scope := storageFixture(t, d, "fixture-storage-concurrent")
	cleanupStorageFixture(t, d, row.ID)
	if _, err := d.ExtensionStorage(t.Context(), scope, fixtureInitial(), fixtureStorageUpdate("0")); err != nil {
		t.Fatal(err)
	}
	other, err := Open(t.Context(), os.Getenv("PERSONA_TEST_DATABASE_URL"), AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	scope.Start = false
	result := make(chan error, 12)
	for i := 0; i < 12; i++ {
		pool := d
		if i%2 == 1 {
			pool = other
		}
		go func() {
			_, err := pool.ExtensionStorage(t.Context(), scope, fixtureInitial(), fixtureStorageIncrement)
			result <- err
		}()
	}
	for i := 0; i < 12; i++ {
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	if value, err := d.ExtensionStorage(t.Context(), scope, fixtureInitial(), fixtureStorageUpdate("read")); err != nil || value != "12" {
		t.Fatal("concurrent durable updates were lost", value, err)
	}
}

// A read changes nothing, so it must not queue on the global budget lock behind
// another installation's write. Every write, including the first insert and a
// run rebind, still waits for it. Each write uses its own installation: a
// timed-out call's server backend keeps its plugins row locked until the budget
// lock frees, and the next write must time out on the budget lock, not that row.
func TestStorageReadDoesNotWaitForBudgetLock(t *testing.T) {
	d := open(t)
	row, scope := storageFixture(t, d, "fixture-budget-read")
	bound, rebind := storageFixture(t, d, "fixture-budget-rebind")
	fresh, insert := storageFixture(t, d, "fixture-budget-insert")
	cleanupStorageFixture(t, d, row.ID, bound.ID, fresh.ID)
	ctx := t.Context()
	for _, s := range []extension.StorageScope{scope, rebind} {
		if _, err := d.ExtensionStorage(ctx, s, fixtureInitial(), fixtureStorageUpdate("before")); err != nil {
			t.Fatal(err)
		}
	}
	holder, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer storageRollback(holder)
	if err := storageBudget(ctx, holder); err != nil {
		t.Fatal(err)
	}
	scope.Start = false
	read, cancel := context.WithTimeout(ctx, time.Second)
	started := time.Now()
	value, err := d.ExtensionStorage(read, scope, fixtureInitial(), fixtureStorageUpdate("read"))
	cancel()
	if err != nil || value != "before" {
		t.Fatal("read waited for the budget lock", time.Since(started), value, err)
	}
	rebind.Run = "fixture-rebound-run"
	for _, write := range []struct {
		name   string
		scope  extension.StorageScope
		update StorageUpdate
	}{{"update", scope, fixtureStorageUpdate("blocked")}, {"rebind", rebind, fixtureStorageUpdate("read")}, {"insert", insert, fixtureStorageUpdate("read")}} {
		call, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err := d.ExtensionStorage(call, write.scope, fixtureInitial(), write.update)
		waited := errors.Is(call.Err(), context.DeadlineExceeded)
		cancel()
		if err == nil || !waited {
			t.Fatal(write.name, "did not wait for the budget lock", err)
		}
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if value, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("after")); err != nil || value != "after" {
		t.Fatal("write after the budget lock was released", value, err)
	}
}

// One installation's calls lock its space row before the budget lock, while
// another's restore and uninstall take the budget lock first. Across two pools
// the two orders must never deadlock (40P01) or lose an update.
func TestStorageLockOrderAcrossInstallations(t *testing.T) {
	d := open(t)
	rowA, scopeA := storageFixture(t, d, "fixture-lock-order-a")
	rowB, scopeB := storageFixture(t, d, "fixture-lock-order-b")
	cleanupStorageFixture(t, d, rowA.ID, rowB.ID)
	ctx := t.Context()
	for _, scope := range []extension.StorageScope{scopeA, scopeB} {
		if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("0")); err != nil {
			t.Fatal(err)
		}
	}
	// Worst case for restore: A's active row under B's extension key. Restoring it
	// as B must fail without locking it while B holds the budget lock.
	var activeA string
	if err := d.pool.QueryRow(ctx, `UPDATE extension_storage_spaces SET extension_key=$2 WHERE plugin=$1 RETURNING id`, rowA.ID, rowB.ID).Scan(&activeA); err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx, os.Getenv("PERSONA_TEST_DATABASE_URL"), AllSets)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	pools := []*DB{d, other}
	scopeA.Start = false
	stop, errs := make(chan struct{}), make(chan error, 8)
	var wrote atomic.Int64
	var wg sync.WaitGroup
	for i := range 8 {
		pool, update := pools[i%2], fixtureStorageUpdate("read")
		if i < 4 {
			update = fixtureStorageIncrement
		}
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := pool.ExtensionStorage(ctx, scopeA, fixtureInitial(), update); err != nil {
					errs <- err
					return
				}
				if i < 4 {
					wrote.Add(1)
				}
			}
		})
	}
	finish := sync.OnceFunc(func() { close(stop); wg.Wait() })
	defer finish()
	for i := range 8 {
		pool := pools[i%2]
		if err := pool.DeleteExtensionRecordRetainingData(ctx, rowB, true); err != nil {
			t.Fatal("uninstall keeping data", i, err)
		}
		var retained string
		if err := d.pool.QueryRow(ctx, `SELECT id FROM extension_storage_spaces WHERE retained AND extension_key=$1`, rowB.ID).Scan(&retained); err != nil {
			t.Fatal(err)
		}
		rowB, scopeB = storageFixture(t, d, rowB.ID)
		scopeB.Owner = true
		if err := pool.RestoreExtensionStorage(ctx, scopeB, activeA, "fixture-steal", "fixture-fingerprint", fixtureInitial(), fixtureStorageUpdate("read")); !errors.Is(err, extension.ErrStorageScope) {
			t.Fatal("restore reached another installation's active space", i, err)
		}
		if err := pool.RestoreExtensionStorage(ctx, scopeB, retained, fmt.Sprint("fixture-request-", i), "fixture-fingerprint", fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
			t.Fatal("restore", i, err)
		}
	}
	finish()
	close(errs)
	for err := range errs {
		t.Fatal("storage call failed while another installation churned", err)
	}
	if value, err := d.ExtensionStorage(ctx, scopeA, fixtureInitial(), fixtureStorageUpdate("read")); err != nil || value != fmt.Sprint(wrote.Load()) {
		t.Fatal("lost updates", value, wrote.Load(), err)
	}
}

func TestStorageTimestampPrecisionMatchesPostgresWithoutLosingFences(t *testing.T) {
	d := open(t)
	// A fresh registry record keeps time.Now's nanoseconds until a reload, and 731 ns would round up wherever
	// something rounded instead of truncating. It is written once, as an install writes it: an overwrite that does
	// not move UpdatedAt past the stored revision gets a later one from the database (#16754), which leaves the
	// record it was handed stale.
	at := time.Now().UTC().Truncate(time.Microsecond).Add(731 * time.Nanosecond)
	row, scope := StorageFixtureAt(t, d, "fixture-storage-nanoseconds", at)
	cleanupStorageFixture(t, d, row.ID)
	if _, err := d.ExtensionStorage(t.Context(), scope, fixtureInitial(), fixtureStorageUpdate("committed")); err != nil {
		t.Fatal("fresh nanosecond registry record could not bind its real Postgres row", err)
	}
	scope.Start = false
	for _, field := range []string{"installation", "revision"} {
		t.Run(field, func(t *testing.T) {
			stale := scope
			if field == "installation" {
				stale.InstalledAt = stale.InstalledAt.Add(time.Microsecond)
			} else {
				stale.UpdatedAt = stale.UpdatedAt.Add(time.Microsecond)
			}
			if _, err := d.ExtensionStorage(t.Context(), stale, fixtureInitial(), fixtureStorageUpdate("must not commit")); !errors.Is(err, extension.ErrStorageScope) {
				t.Fatal("a representable changed timestamp crossed the lifecycle fence", err)
			}
		})
	}
	if value, err := d.ExtensionStorage(t.Context(), scope, fixtureInitial(), fixtureStorageUpdate("read")); err != nil || value != "committed" {
		t.Fatal("refused stale operation changed committed state", value, err)
	}
	if err := d.DeleteExtensionRecordRetainingData(t.Context(), row, true); err != nil {
		t.Fatal("nanosecond uninstall record could not match persisted precision", err)
	}
}

func TestPurgeRetainedSpaceFencesRestoredGenerations(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	row, scope := storageFixture(t, d, "fixture-purge-generation")
	cleanupStorageFixture(t, d, row.ID)
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate("original")); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	target := extension.StorageScope{PublicID: row.ID, Owner: true, InstalledAt: row.InstalledAt}
	rows, err := d.RetainedExtensionStorage(ctx, target)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	source := rows[0].ID
	noMove := func(string) error { return errors.New("unexpected file move") }
	for _, change := range []func(*extension.StorageScope){
		func(s *extension.StorageScope) { s.Owner = false },
		func(s *extension.StorageScope) { s.PublicID = "other" },
		func(s *extension.StorageScope) { s.InstalledAt = s.InstalledAt.Add(time.Microsecond) },
	} {
		wrong := target
		change(&wrong)
		if _, err := d.PurgeRetainedSpace(ctx, wrong, source, noMove); !errors.Is(err, extension.ErrStorageScope) && !errors.Is(err, extension.ErrStorageDenied) {
			t.Fatal("wrong identity reached purge", err)
		}
	}
	newRow, fresh := StorageFixtureAt(t, d, row.ID, row.InstalledAt.Add(time.Second))
	fresh.Owner = true
	if err := d.RestoreExtensionStorage(ctx, fresh, source, "request", "fingerprint", fixtureInitial(), fixtureStorageUpdate("read")); err != nil {
		t.Fatal(err)
	}
	stale := func() {
		t.Helper()
		if _, err := d.PurgeRetainedSpace(ctx, target, source, noMove); !errors.Is(err, extension.ErrStorageScope) {
			t.Fatal("old purge applied to a restored space", err)
		}
	}
	stale()
	if err := d.DeleteExtensionRecordRetainingData(ctx, newRow, true); err != nil {
		t.Fatal(err)
	}
	stale()
	rows, err = d.RetainedExtensionStorage(ctx, target)
	if err != nil || len(rows) != 1 || rows[0].ID != source || rows[0].Generation.UnixMicro() != newRow.InstalledAt.UnixMicro() {
		t.Fatal("new retirement changed", rows, err)
	}
}

func TestPurgeRetainedSpacePreservesOtherGenerations(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	const id = "fixture-purge-isolation"
	cleanupStorageFixture(t, d, id)
	master := mustKey(t)
	install := func(value string) extension.Record {
		t.Helper()
		row, scope := secretFixture(t, d, id, "vault_key")
		if _, err := putManagedFixture(ctx, d, scope, master, "vault_key", value); err != nil {
			t.Fatal(err)
		}
		return row
	}
	first := install("first")
	if err := d.DeleteExtensionRecordRetainingData(ctx, first, true); err != nil {
		t.Fatal(err)
	}
	target := extension.StorageScope{PublicID: id, Owner: true, InstalledAt: first.InstalledAt}
	rows, err := d.RetainedExtensionStorage(ctx, target)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	second := install("second")
	if err := d.DeleteExtensionRecordRetainingData(ctx, second, true); err != nil {
		t.Fatal(err)
	}
	live := install("active")
	if _, err = d.pool.Exec(ctx, `UPDATE plugins SET config='{"live":true}' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	reg := extension.NewRegistry(t.TempDir(), d, nil, 0)
	for _, path := range []string{reg.DataDir(id), reg.BackupDir(id)} {
		if err = os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []bool{true, false} {
		removed, err := reg.PurgeRetainedSpace(ctx, target, rows[0].ID, "owner")
		if err != nil || removed != want {
			t.Fatal(removed, err)
		}
	}
	for _, path := range []string{reg.DataDir(id), reg.BackupDir(id)} {
		if _, err = os.Stat(path); err != nil {
			t.Fatal("removed active directory", err)
		}
	}
	var preserved bool
	if err = d.pool.QueryRow(ctx, `SELECT
		NOT EXISTS(SELECT FROM extension_storage_spaces WHERE id=$1)
		AND NOT EXISTS(SELECT FROM extension_retained_secrets WHERE space_id=$1)
		AND EXISTS(SELECT FROM extension_retained_secrets k JOIN extension_storage_spaces s ON s.id=k.space_id
			WHERE s.extension_key=$2 AND s.retained_installed_at=$3)
		AND EXISTS(SELECT FROM plugins p JOIN extension_storage_spaces s ON p.id=s.plugin JOIN extension_secrets k ON k.space_id=s.id
			WHERE p.id=$2 AND p.enabled AND p.installed_at=$4 AND p.config='{"live":true}' AND s.runtime='fixture-run')`,
		rows[0].ID, id, second.InstalledAt, live.InstalledAt).Scan(&preserved); err != nil || !preserved {
		t.Fatal("purge crossed generations or left a secret", err)
	}
}

func TestPurgeLegacySpaceCannotClaimUnlinkedSettings(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	row, _ := storageFixture(t, d, "fixture-legacy-purge")
	cleanupStorageFixture(t, d, row.ID)
	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatal(err)
	}
	const legacy = "fixture-legacy-purge-id"
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_storage_spaces(id,extension_key,retained,retired_at,state)
		VALUES($1,$2,true,now(),'{}')`, legacy, row.ID); err != nil {
		t.Fatal(err)
	}
	target := extension.StorageScope{PublicID: row.ID, Owner: true}
	items, err := d.RetainedExtensionStorage(ctx, target)
	if err != nil || len(items) != 2 {
		t.Fatal(items, err)
	}
	for _, source := range []string{legacy, "settings"} {
		moved := false
		for _, item := range items {
			if item.ID != source {
				continue
			}
			target.InstalledAt = item.Generation
			removed, err := d.PurgeRetainedSpace(ctx, target, source, func(slot string) error {
				moved = slot == row.StorageKey()
				return nil
			})
			if err != nil || !removed || moved != (source == "settings") {
				t.Fatal("incorrect ownership", item, moved, err)
			}
		}
	}
	if rows, err := d.RetainedExtensionStorage(ctx, target); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

func storageAndSecretsFixture(t *testing.T, d *DB, id string) (extension.Record, extension.StorageScope) {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	storageGrant := &extension.StoragePermission{Patterns: []string{"state/*", "queue/*", "media/*"}, Queues: true, Blobs: true}
	secretsGrant := &extension.SecretsPermission{Keys: []string{"api_key"}}
	r := extension.Record{
		ID: id, Source: extension.SourceInstalled, Origin: "market:example/" + id, MarketKey: "fixture-key", Version: "1.0.0",
		Manifest: json.RawMessage(`{"id":"` + id + `"}`),
		Granted:  extension.Permissions{Storage: storageGrant, Secrets: secretsGrant},
		Enabled:  true, NewInstallation: true, InstalledAt: at, UpdatedAt: at,
	}
	if err := d.PrepareExtensionReinstall(t.Context(), &r); err != nil {
		t.Fatal(err)
	}
	if err := d.PutExtension(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	scope := extension.StorageScope{
		Plugin: id, PublicID: id, InstalledAt: at, UpdatedAt: at, Run: "fixture-run",
		Granted: storageGrant, Secrets: secretsGrant, Start: true,
	}
	if _, err := d.ExtensionStorage(t.Context(), scope, fixtureInitial(), fixtureStorageUpdate("initial")); err != nil {
		t.Fatal(err)
	}
	scope.Start = false
	return r, scope
}

// TestExtensionStorageConcurrentReadsAndManagedSecretsNoBlock verifies that
// concurrent read-only storage operations (get/list), lightweight scope checks
// (storage.request), and OpenManagedSecrets for the same plugin hold FOR SHARE
// locks concurrently without blocking one another.
func TestExtensionStorageConcurrentReadsAndManagedSecretsNoBlock(t *testing.T) {
	d := open(t)
	row, scope := storageAndSecretsFixture(t, d, "fixture-concurrent-for-share")
	cleanupStorageFixture(t, d, row.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Three overlapping transactions (two ExtensionStorageRead + one OpenManagedSecrets)
	// synchronize on a barrier while holding their locks; any FOR UPDATE on plugins or
	// extension_storage_spaces would deadlock until ctx expires.
	entered := make(chan struct{}, 3)
	release := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 4)

	for i := range 2 {
		wg.Go(func() {
			val, err := d.ExtensionStorageRead(ctx, scope, func(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return nil, nil, false, ctx.Err()
				}
				return fixtureStorageUpdate("read")(data, "")
			})
			if err != nil {
				errs <- fmt.Errorf("read %d: %w", i, err)
				return
			}
			if val != "initial" {
				errs <- fmt.Errorf("read %d = %v, want initial", i, val)
			}
		})
	}

	wg.Go(func() {
		err := d.Transaction(ctx, func(tx pgx.Tx) error {
			store, err := OpenManagedSecrets(ctx, tx, scope)
			if err != nil {
				return err
			}
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err = store.List(ctx)
			return err
		})
		if err != nil {
			errs <- fmt.Errorf("OpenManagedSecrets: %w", err)
		}
	})

	for i := range 3 {
		select {
		case <-entered:
		case <-ctx.Done():
			close(release)
			wg.Wait()
			t.Fatalf("concurrent FOR SHARE holders blocked at %d/3: %v", i, ctx.Err())
		}
	}

	// While all three FOR SHARE holders are active, storage.request's lightweight
	// scope check must also complete immediately without blocking.
	if err := d.ExtensionStorageCheckScope(ctx, scope); err != nil {
		close(release)
		wg.Wait()
		t.Fatalf("ExtensionStorageCheckScope blocked behind FOR SHARE holders: %v", err)
	}

	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

// TestExtensionStoragePutAndUninstallStrictlyFenceUnderForShare proves that
// downgrading storageOwner to FOR SHARE still strictly blocks and fences
// PutExtension and DeleteExtensionRecordRetainingData (both acquire FOR UPDATE).
func TestExtensionStoragePutAndUninstallStrictlyFenceUnderForShare(t *testing.T) {
	d := open(t)
	row, scope := storageAndSecretsFixture(t, d, "fixture-forshare-fence")
	cleanupStorageFixture(t, d, row.ID)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Phase 1: PutExtension (FOR UPDATE) must wait for an active FOR SHARE read,
	// and once it commits a new revision, the old scope must be rejected.
	readEntered := make(chan struct{})
	readRelease := make(chan struct{})
	var wg sync.WaitGroup
	readErr := make(chan error, 1)
	wg.Go(func() {
		_, err := d.ExtensionStorageRead(ctx, scope, func(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
			close(readEntered)
			select {
			case <-readRelease:
			case <-ctx.Done():
				return nil, nil, false, ctx.Err()
			}
			return data, "ok", false, nil
		})
		readErr <- err
	})
	<-readEntered

	updated := row
	updated.ExpectedID = row.ID
	updated.ExpectedVersion = row.Version
	updated.ExpectedUpdatedAt = row.UpdatedAt
	updated.UpdatedAt = row.UpdatedAt.Add(time.Second)
	updated.NewInstallation = false

	putDone := make(chan error, 1)
	wg.Go(func() {
		putDone <- d.PutExtension(ctx, updated)
	})

	waitCheck := time.NewTimer(150 * time.Millisecond)
	select {
	case err := <-putDone:
		waitCheck.Stop()
		close(readRelease)
		wg.Wait()
		t.Fatalf("PutExtension bypassed active FOR SHARE lock (err=%v)", err)
	case <-waitCheck.C:
	}

	close(readRelease)
	wg.Wait()
	if err := <-readErr; err != nil {
		t.Fatalf("read failed: %v", err)
	}
	if err := <-putDone; err != nil {
		t.Fatalf("PutExtension after FOR SHARE release failed: %v", err)
	}
	if _, err := d.ExtensionStorageRead(ctx, scope, fixtureStorageUpdate("read")); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatalf("stale scope after PutExtension = %v, want ErrStorageScope", err)
	}
	if err := d.ExtensionStorageCheckScope(ctx, scope); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatalf("stale checkScope after PutExtension = %v, want ErrStorageScope", err)
	}

	// Phase 2: DeleteExtensionRecordRetainingData (uninstall FOR UPDATE) must also
	// wait for an active FOR SHARE read and fence subsequent storage access.
	scope.UpdatedAt = updated.UpdatedAt
	readEntered2 := make(chan struct{})
	readRelease2 := make(chan struct{})
	readErr2 := make(chan error, 1)
	wg.Go(func() {
		_, err := d.ExtensionStorageRead(ctx, scope, func(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
			close(readEntered2)
			select {
			case <-readRelease2:
			case <-ctx.Done():
				return nil, nil, false, ctx.Err()
			}
			return data, "ok", false, nil
		})
		readErr2 <- err
	})
	<-readEntered2

	uninstallDone := make(chan error, 1)
	wg.Go(func() {
		uninstallDone <- d.DeleteExtensionRecordRetainingData(ctx, updated, true)
	})

	waitCheck2 := time.NewTimer(150 * time.Millisecond)
	select {
	case err := <-uninstallDone:
		waitCheck2.Stop()
		close(readRelease2)
		wg.Wait()
		t.Fatalf("uninstall bypassed active FOR SHARE lock (err=%v)", err)
	case <-waitCheck2.C:
	}

	close(readRelease2)
	wg.Wait()
	if err := <-readErr2; err != nil {
		t.Fatalf("phase-2 read failed: %v", err)
	}
	if err := <-uninstallDone; err != nil {
		t.Fatalf("uninstall after FOR SHARE release failed: %v", err)
	}
	if err := d.ExtensionStorageCheckScope(ctx, scope); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatalf("scope after uninstall = %v, want ErrStorageScope", err)
	}
}

// TestExtensionStorageLockTimeoutReturns55P03AndReusesBackendPID verifies that
// SET LOCAL lock_timeout = '2000ms' in ExtensionStorage, ExtensionStorageRead,
// and OpenManagedSecrets fails fast with SQLSTATE 55P03 before a 5s Go RPC
// timeout, increments LockNotAvailableTotal, and keeps the pooled Postgres
// backend PID alive and reused without connection teardown.
func TestExtensionStorageLockTimeoutReturns55P03AndReusesBackendPID(t *testing.T) {
	url := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	base := open(t)
	row, scope := storageAndSecretsFixture(t, base, "fixture-lock-timeout-pid")
	cleanupStorageFixture(t, base, row.ID)

	ctx := t.Context()
	d, err := Open(ctx, url, ManagerSet, WithPoolRole(PoolForeground), WithMaxConns(1))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	var beforePID int32
	if err := d.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&beforePID); err != nil {
		t.Fatalf("read initial backend pid: %v", err)
	}

	blocker, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close(context.Background())
	btx, err := blocker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer btx.Rollback(context.Background())
	var lockedID string
	if err := btx.QueryRow(ctx, `SELECT id FROM plugins WHERE id=$1 FOR UPDATE`, row.ID).Scan(&lockedID); err != nil {
		t.Fatal(err)
	}

	checkLockTimeout := func(name string, fn func(context.Context) error) {
		t.Helper()
		before55P03 := d.PoolStats().LockNotAvailableTotal
		callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		start := time.Now()
		err := fn(callCtx)
		elapsed := time.Since(start)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
			t.Fatalf("%s error = %v (elapsed %s), want SQLSTATE 55P03", name, err, elapsed)
		}
		if elapsed >= 4500*time.Millisecond {
			t.Fatalf("%s waited %s, expected SET LOCAL lock_timeout (2000ms) well below 5s", name, elapsed)
		}
		stats := d.PoolStats()
		if stats.LockNotAvailableTotal != before55P03+1 {
			t.Fatalf("%s LockNotAvailableTotal = %d, want %d", name, stats.LockNotAvailableTotal, before55P03+1)
		}
		if stats.AbnormalDestroyTotal != 0 {
			t.Fatalf("%s tore down pooled connection: AbnormalDestroyTotal=%d", name, stats.AbnormalDestroyTotal)
		}
		var afterPID int32
		if err := d.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&afterPID); err != nil {
			t.Fatalf("%s post-55P03 query failed: %v", name, err)
		}
		if afterPID != beforePID {
			t.Fatalf("%s replaced pooled backend pid %d -> %d, want reuse", name, beforePID, afterPID)
		}
	}

	checkLockTimeout("ExtensionStorage", func(c context.Context) error {
		_, err := d.ExtensionStorage(c, scope, fixtureInitial(), fixtureStorageUpdate("blocked"))
		return err
	})
	checkLockTimeout("ExtensionStorageRead", func(c context.Context) error {
		_, err := d.ExtensionStorageRead(c, scope, fixtureStorageUpdate("read"))
		return err
	})
	checkLockTimeout("ExtensionStorageCheckScope", func(c context.Context) error {
		return d.ExtensionStorageCheckScope(c, scope)
	})
	checkLockTimeout("OpenManagedSecrets", func(c context.Context) error {
		return d.Transaction(c, func(tx pgx.Tx) error {
			_, err := OpenManagedSecrets(c, tx, scope)
			return err
		})
	})

	if err := btx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestRestoreExtensionStorageStrictlyFencesSecretsAndStorage proves that
// RestoreExtensionStorage retains FOR UPDATE on plugins before storageBudget:
//   - an active OpenManagedSecrets writer blocks RestoreExtensionStorage until
//     commit, after which RestoreExtensionStorage sees the committed secret,
//     rejects with ErrStorageScope, and never deletes the committed secret via
//     ON DELETE CASCADE;
//   - concurrent ExtensionStorage mutations and RestoreExtensionStorage serialize
//     cleanly on the plugins lock with zero 40P01 deadlocks.
func TestRestoreExtensionStorageStrictlyFencesSecretsAndStorage(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	// Seed a retained space from an older installation of the same plugin.
	oldRow, oldScope := storageAndSecretsFixture(t, d, "fixture-restore-fence")
	cleanupStorageFixture(t, d, oldRow.ID)
	if _, err := d.ExtensionStorage(ctx, oldScope, fixtureInitial(), fixtureStorageUpdate("retained-data")); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteExtensionRecordRetainingData(ctx, oldRow, true); err != nil {
		t.Fatal(err)
	}
	var retainedID string
	if err := d.pool.QueryRow(ctx, `SELECT id FROM extension_storage_spaces WHERE retained AND extension_key=$1`, oldRow.ID).Scan(&retainedID); err != nil {
		t.Fatal(err)
	}

	// Reinstall cleanly with pristine initial storage state and secrets grant.
	at := oldRow.InstalledAt.Add(time.Second)
	storageGrant := &extension.StoragePermission{Patterns: []string{"state/*"}, Queues: true, Blobs: true}
	secretsGrant := &extension.SecretsPermission{Keys: []string{"api_key"}}
	newRow := extension.Record{
		ID: oldRow.ID, Source: extension.SourceInstalled, Origin: oldRow.Origin, MarketKey: oldRow.MarketKey, Version: oldRow.Version,
		Manifest: oldRow.Manifest, Granted: extension.Permissions{Storage: storageGrant, Secrets: secretsGrant},
		Enabled: true, NewInstallation: true, InstalledAt: at, UpdatedAt: at,
	}
	if err := d.PrepareExtensionReinstall(ctx, &newRow); err != nil {
		t.Fatal(err)
	}
	if err := d.PutExtension(ctx, newRow); err != nil {
		t.Fatal(err)
	}
	scope := extension.StorageScope{
		Plugin: newRow.StorageKey(), PublicID: newRow.ID, InstalledAt: at, UpdatedAt: at, Run: "new-run",
		Granted: storageGrant, Secrets: secretsGrant, Start: true,
	}
	// Create pristine space matching fixtureInitial().
	if _, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), func(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
		return data, nil, false, nil
	}); err != nil {
		t.Fatal(err)
	}
	scope.Start = false

	// Phase 1: Hold OpenManagedSecrets (FOR SHARE on plugins), start RestoreExtensionStorage
	// (FOR UPDATE on plugins), write a secret and commit; restore must wait for the secret
	// tx, fail with ErrStorageScope (not pristine), and preserve the committed secret.
	secretEntered := make(chan struct{})
	secretProceed := make(chan struct{})
	var wg sync.WaitGroup
	secretErr := make(chan error, 1)
	wg.Go(func() {
		secretErr <- d.Transaction(ctx, func(tx pgx.Tx) error {
			store, err := OpenManagedSecrets(ctx, tx, scope)
			if err != nil {
				return err
			}
			close(secretEntered)
			select {
			case <-secretProceed:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err = store.Put(ctx, "api_key", "sealed-secret-value", false)
			return err
		})
	})
	<-secretEntered

	ownerScope := scope
	ownerScope.Owner = true
	restoreErr := make(chan error, 1)
	wg.Go(func() {
		restoreErr <- d.RestoreExtensionStorage(ctx, ownerScope, retainedID, "req-restore-1", "fp-restore-1", fixtureInitial(), fixtureStorageUpdate("read"))
	})

	waitCheck := time.NewTimer(150 * time.Millisecond)
	select {
	case err := <-restoreErr:
		waitCheck.Stop()
		close(secretProceed)
		wg.Wait()
		t.Fatalf("RestoreExtensionStorage bypassed active OpenManagedSecrets FOR SHARE lock (err=%v)", err)
	case <-waitCheck.C:
	}

	close(secretProceed)
	wg.Wait()
	if err := <-secretErr; err != nil {
		t.Fatalf("secret Put failed: %v", err)
	}
	if err := <-restoreErr; !errors.Is(err, extension.ErrStorageScope) {
		t.Fatalf("RestoreExtensionStorage after committed secret = %v, want ErrStorageScope", err)
	}
	// Verify the committed secret was NOT silently deleted by ON DELETE CASCADE.
	var sealed string
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		store, err := OpenManagedSecrets(ctx, tx, scope)
		if err != nil {
			return err
		}
		var err2 error
		sealed, _, err2 = store.Get(ctx, "api_key")
		return err2
	}); err != nil || sealed != "sealed-secret-value" {
		t.Fatalf("committed secret lost after concurrent RestoreExtensionStorage: sealed=%q err=%v", sealed, err)
	}

	// Phase 2: Stress concurrent ExtensionStorage writes vs RestoreExtensionStorage
	// to verify lock ordering (plugins FOR UPDATE before storageBudget) causes zero 40P01 deadlocks.
	var stressWG sync.WaitGroup
	var deadlockErr atomic.Value
	for i := range 6 {
		stressWG.Go(func() {
			for j := range 5 {
				var err error
				if i%2 == 0 {
					_, err = d.ExtensionStorage(ctx, scope, fixtureInitial(), fixtureStorageUpdate(fmt.Sprintf("v-%d-%d", i, j)))
				} else {
					err = d.RestoreExtensionStorage(ctx, ownerScope, retainedID, fmt.Sprintf("req-%d-%d", i, j), "fp", fixtureInitial(), fixtureStorageUpdate("read"))
				}
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
					deadlockErr.Store(err)
				}
			}
		})
	}
	stressWG.Wait()
	if err := deadlockErr.Load(); err != nil {
		t.Fatalf("AB-BA deadlock detected between RestoreExtensionStorage and ExtensionStorage: %v", err)
	}
}

// TestExtensionStorageConcurrentStartSerializesWithoutUniqueViolation verifies
// that concurrent ExtensionStorage(scope.Start=true) calls on a freshly installed
// plugin with no space row yet serialize via FOR UPDATE on plugins and never hit
// Postgres unique constraint violation (23505), and that a run replacement fences
// concurrent OpenManagedSecrets callers from the retired run.
func TestExtensionStorageConcurrentStartSerializesWithoutUniqueViolation(t *testing.T) {
	d := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	at := time.Now().UTC().Truncate(time.Microsecond)
	storageGrant := &extension.StoragePermission{Patterns: []string{"state/*"}, Queues: true, Blobs: true}
	secretsGrant := &extension.SecretsPermission{Keys: []string{"api_key"}}
	row := extension.Record{
		ID: "fixture-concurrent-start", Source: extension.SourceInstalled, Origin: "market:example/fixture-concurrent-start",
		MarketKey: "fixture-key", Version: "1.0.0", Manifest: json.RawMessage(`{"id":"fixture-concurrent-start"}`),
		Granted: extension.Permissions{Storage: storageGrant, Secrets: secretsGrant},
		Enabled: true, NewInstallation: true, InstalledAt: at, UpdatedAt: at,
	}
	cleanupStorageFixture(t, d, row.ID)
	if err := d.PrepareExtensionReinstall(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if err := d.PutExtension(ctx, row); err != nil {
		t.Fatal(err)
	}

	startGate := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Go(func() {
			<-startGate
			scope := extension.StorageScope{
				Plugin: row.StorageKey(), PublicID: row.ID, InstalledAt: at, UpdatedAt: at,
				Run: fmt.Sprintf("start-run-%d", i), Granted: storageGrant, Secrets: secretsGrant, Start: true,
			}
			_, err := d.ExtensionStorage(ctx, scope, fixtureInitial(), func(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
				return data, nil, false, nil
			})
			if err != nil {
				errs <- err
			}
		})
	}
	close(startGate)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent ExtensionStorage(Start=true) failed: %v", err)
	}

	// Verify run replacement (Start=true) strictly fences an active OpenManagedSecrets
	// transaction on the old run via FOR UPDATE on plugins.
	var activeRun string
	if err := d.pool.QueryRow(ctx, `SELECT runtime FROM extension_storage_spaces WHERE plugin=$1 AND NOT retained`, row.StorageKey()).Scan(&activeRun); err != nil {
		t.Fatal(err)
	}
	oldScope := extension.StorageScope{
		Plugin: row.StorageKey(), PublicID: row.ID, InstalledAt: at, UpdatedAt: at,
		Run: activeRun, Granted: storageGrant, Secrets: secretsGrant,
	}
	newScope := oldScope
	newScope.Run = "replacement-run"
	newScope.Start = true

	secretEntered := make(chan struct{})
	secretRelease := make(chan struct{})
	secretErr := make(chan error, 1)
	wg.Go(func() {
		secretErr <- d.Transaction(ctx, func(tx pgx.Tx) error {
			store, err := OpenManagedSecrets(ctx, tx, oldScope)
			if err != nil {
				return err
			}
			close(secretEntered)
			select {
			case <-secretRelease:
			case <-ctx.Done():
				return ctx.Err()
			}
			_, err = store.Put(ctx, "api_key", "from-old-run", false)
			return err
		})
	})
	<-secretEntered

	replaceDone := make(chan error, 1)
	wg.Go(func() {
		_, err := d.ExtensionStorage(ctx, newScope, fixtureInitial(), func(data json.RawMessage, _ string) (json.RawMessage, any, bool, error) {
			return data, nil, false, nil
		})
		replaceDone <- err
	})

	waitCheck := time.NewTimer(150 * time.Millisecond)
	select {
	case err := <-replaceDone:
		waitCheck.Stop()
		close(secretRelease)
		wg.Wait()
		t.Fatalf("Start=true run replacement bypassed active OpenManagedSecrets FOR SHARE lock (err=%v)", err)
	case <-waitCheck.C:
	}

	close(secretRelease)
	wg.Wait()
	if err := <-secretErr; err != nil {
		t.Fatalf("old-run secret Put before switch failed: %v", err)
	}
	if err := <-replaceDone; err != nil {
		t.Fatalf("run replacement failed: %v", err)
	}
	// After replacement commits, oldScope is fenced out of OpenManagedSecrets.
	if err := d.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := OpenManagedSecrets(ctx, tx, oldScope)
		return err
	}); !errors.Is(err, extension.ErrStorageScope) {
		t.Fatalf("retired run OpenManagedSecrets = %v, want ErrStorageScope", err)
	}
}

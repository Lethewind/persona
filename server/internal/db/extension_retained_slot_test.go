package db

import (
	"testing"
	"time"
)

// TestRetainedSlotExistsRealPostgres exercises the real SQL behind
// DB.RetainedSlotExists against the actual extension_retained_settings schema
// (columns storage_id / extension_key). The in-memory retention double used by
// the extension package cannot prove the column names or the OR predicate, so
// this test runs only with a real Postgres (it skips without
// PERSONA_TEST_DATABASE_URL, like the rest of the package).
func TestRetainedSlotExistsRealPostgres(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	// Use deliberately distinct values: storage_id is the opaque slot while
	// extension_key is the logical extension identity, and the query must match
	// a retained row by either column.
	const storageID = "retained-slot-storage-probe"
	const extensionKey = "retained-slot-extension-probe"

	// 1. No retained slot yet: neither identity hits.
	if ok, err := d.RetainedSlotExists(ctx, storageID); err != nil || ok {
		t.Fatalf("empty table: RetainedSlotExists(storage=%q) = %v, %v; want false, nil", storageID, ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, extensionKey); err != nil || ok {
		t.Fatalf("empty table: RetainedSlotExists(key=%q) = %v, %v; want false, nil", extensionKey, ok, err)
	}

	// 2. A retained generation exists (the same row shape the uninstall hook
	// inserts). It must be found by storage_id and by extension_key.
	installedAt := time.Now().UTC()
	if _, err := d.pool.Exec(ctx, `INSERT INTO extension_retained_settings
		(storage_id, extension_key, installed_at, provider, version, config)
		VALUES ($1, $2, $3, $4, $5, '{}'::jsonb)`,
		storageID, extensionKey, installedAt, "fixture-provider", "1.0.0"); err != nil {
		t.Fatalf("insert retained settings: %v", err)
	}
	if ok, err := d.RetainedSlotExists(ctx, storageID); err != nil || !ok {
		t.Fatalf("after retain: RetainedSlotExists(storage=%q) = %v, %v; want true, nil", storageID, ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, extensionKey); err != nil || !ok {
		t.Fatalf("after retain: RetainedSlotExists(key=%q) = %v, %v; want true, nil", extensionKey, ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, "unrelated-slot"); err != nil || ok {
		t.Fatalf("unrelated identity: RetainedSlotExists = %v, %v; want false, nil", ok, err)
	}

	// 3. Retained data is cleaned up: the slot is no longer reported.
	if _, err := d.pool.Exec(ctx, `DELETE FROM extension_retained_settings WHERE storage_id = $1 AND extension_key = $2`,
		storageID, extensionKey); err != nil {
		t.Fatalf("delete retained settings: %v", err)
	}
	if ok, err := d.RetainedSlotExists(ctx, storageID); err != nil || ok {
		t.Fatalf("after cleanup: RetainedSlotExists(storage=%q) = %v, %v; want false, nil", storageID, ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, extensionKey); err != nil || ok {
		t.Fatalf("after cleanup: RetainedSlotExists(key=%q) = %v, %v; want false, nil", extensionKey, ok, err)
	}
}

// TestRetainedSlotExistsFindsUninstalledRetentionRealPostgres proves the
// production uninstall-with-retention hook (not a hand-written INSERT) leaves a
// row that RetainedSlotExists can see, and that removing the retained row
// clears the verdict.
func TestRetainedSlotExistsFindsUninstalledRetentionRealPostgres(t *testing.T) {
	d := open(t)
	ctx := t.Context()

	const id = "retained-slot-uninstall-probe"
	row, _ := storageFixture(t, d, id)
	cleanupStorageFixture(t, d, id)

	if ok, err := d.RetainedSlotExists(ctx, row.StorageKey()); err != nil || ok {
		t.Fatalf("before uninstall: RetainedSlotExists(%q) = %v, %v; want false, nil", row.StorageKey(), ok, err)
	}

	if err := d.DeleteExtensionRecordRetainingData(ctx, row, true); err != nil {
		t.Fatalf("uninstall retaining data: %v", err)
	}
	if ok, err := d.RetainedSlotExists(ctx, row.StorageKey()); err != nil || !ok {
		t.Fatalf("after uninstall-retain: RetainedSlotExists(storage key %q) = %v, %v; want true, nil",
			row.StorageKey(), ok, err)
	}
	if ok, err := d.RetainedSlotExists(ctx, row.ID); err != nil || !ok {
		t.Fatalf("after uninstall-retain: RetainedSlotExists(id %q) = %v, %v; want true, nil", row.ID, ok, err)
	}

	// The owner purge path removes the retained settings row; mirror its DELETE
	// and confirm the collision verdict clears.
	if _, err := d.pool.Exec(ctx, `DELETE FROM extension_retained_settings WHERE extension_key = $1`, row.ID); err != nil {
		t.Fatalf("purge retained settings: %v", err)
	}
	if ok, err := d.RetainedSlotExists(ctx, row.StorageKey()); err != nil || ok {
		t.Fatalf("after purge: RetainedSlotExists(%q) = %v, %v; want false, nil", row.StorageKey(), ok, err)
	}
}

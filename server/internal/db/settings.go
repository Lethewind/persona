package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/db/settingmap"
)

// ---- settings ----

// Each side has its own settings (docs/server/server.md "Migrations"): the hub's in hub_settings, a manager's in settings.
// A database opened for the hub alone reads and writes the hub's; one opened for a manager (or for both, in tests)
// the manager's. Neither side reads the other's keys: what one needs of the other comes over the bus.

// hubKeys are the hub's settings keys from before hub_settings (migrations/hub/0421_hub_settings.sql copies them
// once), and hubKeyPrefixes the families of them. On a database shared with the default manager they are kept in
// settings too, for a hub build from before: every write of one goes through PutSetting / TakeSetting (CompareSetting
// does not keep them there; the hub uses it for none).
var (
	hubKeys = []string{"hub_id", "user_locale", "look", "hub_update", "hub.event_log", "hub.assistant_profile",
		"hub.extensions_report", "managers.default", "managers.machines", "sessions.deleted", "persona_tiers", "pins",
		"mutes", "mesh.epoch", "mesh.records"}
	hubKeyPrefixes = []string{"codex_inventory/"}
)

// isHubKey: key is one of the hub's from before hub_settings.
func isHubKey(key string) bool {
	if slices.Contains(hubKeys, key) {
		return true
	}
	for _, p := range hubKeyPrefixes {
		if strings.HasPrefix(key, p) {
			return true
		}
	}
	return false
}

// keepForOlderHub writes (raw nil: deletes) a hub key in the shared settings table as well, in tx with the write to
// hub_settings (one now(): the same updated_at), so a hub build from before hub_settings that is switched back to
// starts from the values in effect, and followOlderHub then takes only what that build changed after.
func (d *DB) keepForOlderHub(ctx context.Context, tx pgx.Tx, key string, raw []byte) error {
	if raw == nil {
		_, err := tx.Exec(ctx, `DELETE FROM settings WHERE key = $1`, key)
		return err
	}
	var err error
	raw, err = sanitizeSettingJSONB(key, raw)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES ($1, $2, now())
		ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()`, key, raw)
	return err
}

// followOlderHub takes up what a hub build from before hub_settings wrote in the settings table it shares with the
// default manager, at every start of the hub: a switch back to such a build (blue-green, docs/operations/hub-restart.md) and
// forward again keeps the changes made meanwhile. A key it wrote later than this build is taken, its event log
// hand-over too; taking a hand-over removes it from both tables (a hand-over is read once: left there, a later switch
// back would resume a stale stream).
func (d *DB) followOlderHub(ctx context.Context) error {
	_, err := d.sharedWithOlderHub(ctx)
	return err
}

// sharedWithOlderHub: the hub's database has the default manager's settings table, where a hub build from before
// hub_settings reads and writes the hub's keys. It is looked for until it is there (on a fresh install the hub
// opens the database before its default manager makes that table); the first time it is, that build's later writes
// are taken up and the values in effect are written there too (syncOlderHub).
func (d *DB) sharedWithOlderHub(ctx context.Context) (bool, error) {
	if d.sets != HubSet {
		return false, nil
	}
	if d.olderHub.Load() {
		return true, nil
	}
	var shared bool
	if err := d.pool.QueryRow(ctx, `SELECT to_regclass('settings') IS NOT NULL`).Scan(&shared); err != nil || !shared {
		return false, err
	}
	d.olderMu.Lock()
	defer d.olderMu.Unlock()
	if d.olderHub.Load() {
		return true, nil
	}
	if err := d.syncOlderHub(ctx); err != nil {
		if d.olderHubGone(err) {
			return false, nil // dropped since it was looked for
		}
		return false, err
	}
	d.olderHub.Store(true)
	return true, nil
}

// syncOlderHub, in one transaction: takes up what an older build wrote to settings later than this one did (its
// event log hand-over too), drops this build's own hand-over that an older build took meanwhile (a hand-over is read
// once: resumed again, it would replay a stream that went on without it), and writes the hub's other values in effect
// to settings, so an older build switched back to starts from them. The shared table is locked first, as every write of
// a hub key starts there (keepForOlderHub, then hub_settings): one lock order, rows that are not there yet included.
func (d *DB) syncOlderHub(ctx context.Context) error {
	var like []string
	for _, p := range hubKeyPrefixes {
		like = append(like, strings.ReplaceAll(p, "_", `\_`)+"%")
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `LOCK TABLE settings IN SHARE ROW EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("hub settings: lock the shared table: %w", err)
		}
		// Since when this database's hub keys are kept in settings too: only a hand-over written from then on was there
		// for an older build to take.
		if _, err := tx.Exec(ctx, `INSERT INTO hub_settings (key, value, updated_at) VALUES ($1, 'true', now())
			ON CONFLICT (key) DO NOTHING`, mirroredSinceKey); err != nil {
			return fmt.Errorf("hub settings: %s: %w", mirroredSinceKey, err)
		}
		// Written to both tables when this build stopped (keepForOlderHub), gone from settings: an older build served in
		// between and took it. Taking it removes both (TakeSetting); until then both copies stay.
		if _, err := tx.Exec(ctx, `DELETE FROM hub_settings h WHERE h.key = 'hub.event_log'
			AND NOT EXISTS (SELECT 1 FROM settings WHERE key = 'hub.event_log')
			AND h.updated_at >= (SELECT updated_at FROM hub_settings WHERE key = $1)`, mirroredSinceKey); err != nil {
			return fmt.Errorf("hub settings: the event log an older build took: %w", err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO hub_settings AS h (key, value, updated_at)
			SELECT key, value, updated_at FROM settings WHERE key = ANY($1) OR key LIKE ANY($2)
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at
			WHERE h.updated_at < EXCLUDED.updated_at`, hubKeys, like); err != nil {
			return fmt.Errorf("hub settings: what an older build wrote: %w", err)
		}
		// Not the event log: a hand-over only in hub_settings was never there for an older build (written before
		// settings was), and stays this build's to take (loadEventLog).
		if _, err := tx.Exec(ctx, `INSERT INTO settings AS s (key, value, updated_at)
			SELECT key, value, updated_at FROM hub_settings WHERE (key = ANY($1) OR key LIKE ANY($2)) AND key <> 'hub.event_log'
			ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = EXCLUDED.updated_at
			WHERE s.updated_at < EXCLUDED.updated_at`, hubKeys, like); err != nil {
			return fmt.Errorf("hub settings: kept for an older build: %w", err)
		}
		return nil
	})
}

// mirroredSinceKey is the hub's setting whose updated_at is when it began keeping its keys in the shared settings
// table too (syncOlderHub's first run on the database).
const mirroredSinceKey = "hub.settings_mirrored_since"

// olderHubGone: err is the shared settings table missing (dropped since it was found): the hub's keys are no longer
// kept there, and the write is tried again on hub_settings alone.
func (d *DB) olderHubGone(err error) bool {
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == "42P01" && d.sets == HubSet {
		d.olderHub.Store(false)
		return true
	}
	return false
}

// settingsTable is the table Setting and the rest use: hub_settings for the hub's database, settings otherwise.
func (d *DB) settingsTable() string {
	if d.sets == HubSet {
		return "hub_settings"
	}
	return "settings"
}

// Setting decodes the value stored under key into out; it reports false when the key is unset.
func (d *DB) Setting(ctx context.Context, key string, out any) (bool, error) {
	if d.sets != HubSet {
		if e, ok := d.probationOverlay.lookup(key); ok {
			if e.deleted {
				return false, nil
			}
			return true, json.Unmarshal(e.raw, out)
		}
	}
	var raw []byte
	err := d.pool.QueryRow(ctx, `SELECT `+settingmap.Value(d.settingsTable(), key)+` FROM `+d.settingsTable()+` WHERE key = $1`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

// SettingsPrefix returns the raw values of every key under prefix. Callers that migrate a whole family use this
// instead of a catalog, so dormant and unknown records are not skipped.
func (d *DB) SettingsPrefix(ctx context.Context, prefix string) (map[string]json.RawMessage, error) {
	const limit = 100000
	rows, err := d.pool.Query(ctx, `SELECT key, `+settingmap.Value(d.settingsTable())+` FROM `+d.settingsTable()+` WHERE starts_with(key, $1) LIMIT $2`, prefix, limit+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	values := map[string]json.RawMessage{}
	for rows.Next() {
		if len(values) == limit {
			return nil, fmt.Errorf("settings prefix %q has more than %d keys", prefix, limit)
		}
		var key string
		var raw json.RawMessage
		if err := rows.Scan(&key, &raw); err != nil {
			return nil, err
		}
		values[key] = raw
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if d.sets != HubSet {
		d.probationOverlay.applyToMap(values, nil, prefix)
	}
	return values, nil
}

func (d *DB) PutSetting(ctx context.Context, key string, v any) error {
	if settingmap.Split(d.settingsTable(), key) {
		if change, ok := v.(archiveClose); ok && key == "sessions.archived" {
			return d.closeArchiveMember(ctx, key, change)
		}
	}
	if d.sets != HubSet && d.probationOverlay.isWritable(key) {
		raw, err := marshalSettingJSONB(key, v)
		if err != nil {
			return err
		}
		if d.probationOverlay.tryPut(key, raw) {
			return nil
		}
	}
	if settingmap.Split(d.settingsTable(), key) {
		return d.PutSettings(ctx, map[string]any{key: v})
	}
	raw, err := marshalSettingJSONB(key, v)
	if err != nil {
		return err
	}
	put := func(q execer) error {
		_, err := q.Exec(ctx, `INSERT INTO `+d.settingsTable()+` (key, value, updated_at) VALUES ($1, $2, now())
			ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()`, key, raw)
		return err
	}
	if !isHubKey(key) {
		if l := d.writerLease.Load(); l != nil && d.sets != HubSet {
			if key == ManagerWriterLeaseKey {
				return ErrWriterLeaseLost
			}
			return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
				if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
					return err
				}
				return put(tx)
			})
		}
		return put(d.pool)
	}
	if shared, err := d.sharedWithOlderHub(ctx); err != nil || !shared {
		if err != nil {
			return err
		}
		return put(d.pool)
	}
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if err := d.keepForOlderHub(ctx, tx, key, raw); err != nil { // the shared table first: one lock order
			return err
		}
		return put(tx)
	})
	if d.olderHubGone(err) {
		return put(d.pool)
	}
	return err
}

// PutDispatchWriterSetting writes a manager setting only when the context carries the
// dispatch writer fence, checking the run in the same transaction as the write. It is
// a manager-side write path; the generic hub-reachable PutSetting stays free of the
// dispatch table graph so the hub store guard keeps its table ownership boundary.
func (d *DB) PutDispatchWriterSetting(ctx context.Context, key string, v any) error {
	w, ok := ctx.Value(dispatchWriter{}).(dispatchWriter)
	if !ok || key != TodoStagesKey {
		return d.PutSetting(ctx, key, v)
	}
	raw, err := marshalSettingJSONB(key, v)
	if err != nil {
		return err
	}
	return d.Transaction(ctx, func(tx pgx.Tx) error {
		if err := checkDispatchWriter(ctx, tx, w.todo, w.machine, w.session); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO `+d.settingsTable()+` (key, value, updated_at) VALUES ($1, $2, now())
			ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()`, key, raw)
		return err
	})
}

// UpdateSetting edits the current value under a row lock, including on the
// first write. edit receives nil for a missing key and returns nil to leave
// the value alone. It must do no I/O. Only a successful commit returns a value.
func (d *DB) UpdateSetting(ctx context.Context, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if isHubKey(key) {
		return nil, fmt.Errorf("update setting: %s is a hub key", key)
	}
	if saved, handled, err := d.overlayUpdateSetting(ctx, key, edit); handled {
		return saved, err
	}
	var saved json.RawMessage
	err := pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		var err error
		saved, err = d.updateSettingTx(ctx, tx, key, edit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return saved, nil
}

func (d *DB) updateSettingTx(ctx context.Context, tx pgx.Tx, key string, edit func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	if isHubKey(key) {
		return nil, fmt.Errorf("update setting: %s is a hub key", key)
	}
	if l := d.writerLease.Load(); l != nil && d.sets != HubSet {
		if key == ManagerWriterLeaseKey {
			return nil, ErrWriterLeaseLost
		}
		if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
			return nil, err
		}
	}
	table := d.settingsTable()
	tag, err := tx.Exec(ctx, `INSERT INTO `+table+` (key, value) VALUES ($1, 'null')
		ON CONFLICT (key) DO NOTHING`, key)
	if err != nil {
		return nil, err
	}
	missing := tag.RowsAffected() == 1
	var current json.RawMessage
	if !missing {
		if settingmap.Split(table, key) {
			// Lock before reading children on a fresh snapshot after any wait.
			if _, err := tx.Exec(ctx, `SELECT FROM settings WHERE key=$1 FOR UPDATE`, key); err != nil {
				return nil, err
			}
		}
		if err := tx.QueryRow(ctx, `SELECT `+settingmap.Value(table, key)+` FROM `+table+` WHERE key = $1 FOR UPDATE`, key).Scan(&current); err != nil {
			return nil, err
		}
	}
	next, err := edit(current)
	if err != nil {
		return nil, err
	}
	if next == nil {
		if missing {
			_, err = tx.Exec(ctx, `DELETE FROM `+table+` WHERE key = $1`, key)
		}
		return current, err
	}
	next, err = sanitizeSettingJSONB(key, next)
	if err != nil {
		return nil, err
	}
	if settingmap.Split(table, key) {
		_, _, err := settingmap.Put(ctx, tx, key, next, -1)
		return next, err
	}
	var saved json.RawMessage
	err = tx.QueryRow(ctx, `UPDATE `+table+` SET value = $2, updated_at = now()
		WHERE key = $1 RETURNING value`, key, next).Scan(&saved)
	return saved, err
}

// PutSettings writes several settings in one transaction: all of them or none (a model profile's switch writes the
// categories it sets, the launchers and what it replaced together, docs/assistant/model-profiles.md). Only keys of this
// database's own: a hub key, kept for an older hub too, goes through PutSetting.
func (d *DB) PutSettings(ctx context.Context, values map[string]any) error {
	if d.sets != HubSet && d.probationOverlay.active.Load() {
		keys, raws, err := encodeSettings(values)
		if err != nil {
			return err
		}
		if d.probationOverlay.tryPutMany(keys, raws) {
			return nil
		}
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error { return d.PutSettingsTx(ctx, tx, values) })
}

// PutSettingsTx writes several settings in the caller's transaction, with the same encoding and writer-lease checks.
func (d *DB) PutSettingsTx(ctx context.Context, tx pgx.Tx, values map[string]any) error {
	keys, raws, err := encodeSettings(values)
	if err != nil {
		return err
	}
	if l := d.writerLease.Load(); l != nil && d.sets != HubSet {
		if slices.Contains(keys, ManagerWriterLeaseKey) {
			return ErrWriterLeaseLost
		}
		if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
			return err
		}
	}
	return putSettings(ctx, tx, d.settingsTable(), keys, raws)
}

func encodeSettings(values map[string]any) ([]string, [][]byte, error) {
	keys := slices.Sorted(maps.Keys(values)) // one lock order
	raws := make([][]byte, len(keys))
	for i, key := range keys {
		if isHubKey(key) {
			return nil, nil, fmt.Errorf("put settings: %s is a hub key", key)
		}
		raw, err := marshalSettingJSONB(key, values[key])
		if err != nil {
			return nil, nil, err
		}
		raws[i] = raw
	}
	return keys, raws, nil
}

func putSettings(ctx context.Context, q pgx.Tx, table string, keys []string, raws [][]byte) error {
	for i, key := range keys {
		if settingmap.Split(table, key) {
			if _, _, err := settingmap.Put(ctx, q, key, raws[i], -1); err != nil {
				return err
			}
			continue
		}
		if _, err := q.Exec(ctx, `INSERT INTO `+table+` (key, value, updated_at) VALUES ($1, $2, now())
			ON CONFLICT (key) DO UPDATE SET value = $2, updated_at = now()`, key, raws[i]); err != nil {
			return err
		}
	}
	return nil
}

// execer is a pool or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// TakeSetting is Setting that also removes the key, in one statement: a value meant to be read once (the event log a
// stopping hub hands to the next one, docs/operations/hub-restart.md) is never read twice.
func (d *DB) TakeSetting(ctx context.Context, key string, out any) (bool, error) {
	if d.sets != HubSet && !isHubKey(key) {
		if key == ManagerWriterLeaseKey {
			return false, ErrWriterLeaseLost
		}
		if found, handled, err := d.overlayTakeSetting(ctx, key, out); handled {
			return found, err
		}
	}
	var raw []byte
	shared := false
	if isHubKey(key) {
		var err error
		if shared, err = d.sharedWithOlderHub(ctx); err != nil {
			return false, err
		}
	}
	take := func(shared bool) error {
		return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
			if !isHubKey(key) && d.sets != HubSet {
				if l := d.writerLease.Load(); l != nil {
					if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
						return err
					}
				}
			}
			if shared { // taken: not there for an older build either (the shared table first: one lock order)
				if err := d.keepForOlderHub(ctx, tx, key, nil); err != nil {
					return err
				}
			}
			if settingmap.Split(d.settingsTable(), key) {
				if _, err := tx.Exec(ctx, `SELECT FROM settings WHERE key=$1 FOR UPDATE`, key); err != nil {
					return err
				}
			}
			return tx.QueryRow(ctx, `DELETE FROM `+d.settingsTable()+` WHERE key = $1 RETURNING `+settingmap.Value(d.settingsTable(), key), key).Scan(&raw)
		})
	}
	err := take(shared)
	if shared && d.olderHubGone(err) {
		err = take(false)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

// lockSettingKeyTx serializes writers and missing-row revision readers on one setting key without locking
// unrelated settings rows. Advisory locks are transaction-scoped and released automatically on commit/rollback.
func lockSettingKeyTx(ctx context.Context, tx pgx.Tx, key string, exclusive bool) error {
	if exclusive {
		_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1, 0))`, key)
	return err
}

// CompareSetting atomically replaces a versioned setting without losing another writer's update.
// A cleared binding keeps its revision, so restoring defaults does not reset concurrency history.
func (d *DB) CompareSetting(ctx context.Context, key string, revision int64, value any) (bool, error) {
	raw, err := marshalSettingJSONB(key, value)
	if err != nil {
		return false, err
	}
	if ok, handled, err := d.overlayCompareSetting(ctx, key, revision, raw); handled {
		return ok, err
	}
	l := d.writerLease.Load()
	checkLease := l != nil && d.sets != HubSet && !isHubKey(key)
	if checkLease && key == ManagerWriterLeaseKey {
		return false, ErrWriterLeaseLost
	}
	var ok bool
	err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if checkLease {
			if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
				return err
			}
		}
		if err := lockSettingKeyTx(ctx, tx, key, true); err != nil {
			return err
		}
		var cerr error
		ok, cerr = compareSetting(ctx, tx, d.settingsTable(), key, revision, raw)
		return cerr
	})
	return ok, err
}

// ErrSettingRevisionConflict is returned by an error-only write when its expected revision is stale.
var ErrSettingRevisionConflict = errors.New("setting revision conflict")

// SettingsRollbackError means a revision transaction definitely did not commit. An adapter that
// loses the result must not mark its own transport error as a rollback.
type SettingsRollbackError struct{ Err error }

func (e *SettingsRollbackError) Error() string { return e.Err.Error() }
func (e *SettingsRollbackError) Unwrap() error { return e.Err }

// SettingWithRevision decodes a manager setting and returns its monotonic row revision (0 and false when absent).
func (d *DB) SettingWithRevision(ctx context.Context, key string, out any) (int64, bool, error) {
	if d.sets == HubSet {
		return 0, false, errors.New("setting revision requires a manager database")
	}
	if d.probationOverlay.active.Load() {
		raw, rev, found, err := d.overlayCurrentRawAndRev(ctx, key)
		if err != nil || !found {
			return rev, found, err
		}
		return rev, true, json.Unmarshal(raw, out)
	}
	var raw []byte
	var rev int64
	err := d.pool.QueryRow(ctx, `SELECT `+settingmap.Value(d.settingsTable(), key)+`, revision FROM `+d.settingsTable()+` WHERE key = $1`, key).Scan(&raw, &rev)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return rev, true, json.Unmarshal(raw, out)
}

// SettingsWithRevisions decodes manager settings and their row revisions in one statement
// snapshot. Include absent keys with revision zero so CompareSettingsRevisions also checks
// concurrent first inserts. Missing rows leave their destinations unchanged.
func (d *DB) SettingsWithRevisions(ctx context.Context, out map[string]any) (map[string]int64, error) {
	if d.sets == HubSet {
		return nil, errors.New("setting revisions require a manager database")
	}
	revisions := make(map[string]int64, len(out))
	for key := range out {
		revisions[key] = 0
	}
	var dbKeys []string
	if d.probationOverlay.active.Load() {
		for key := range out {
			if e, ok := d.probationOverlay.lookup(key); ok {
				if e.deleted {
					continue
				}
				raw, rev, found, err := d.overlayCurrentRawAndRev(ctx, key)
				if err != nil {
					return nil, err
				}
				if found {
					if err := json.Unmarshal(raw, out[key]); err != nil {
						return nil, err
					}
					revisions[key] = rev
				}
				continue
			}
			dbKeys = append(dbKeys, key)
		}
		if len(dbKeys) == 0 {
			return revisions, nil
		}
	} else {
		dbKeys = slices.Collect(maps.Keys(out))
	}
	rows, err := d.pool.Query(ctx, `SELECT key, `+settingmap.Value(d.settingsTable())+`, revision FROM `+d.settingsTable()+` WHERE key = ANY($1)`, dbKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var raw []byte
		var revision int64
		if err := rows.Scan(&key, &raw, &revision); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, out[key]); err != nil {
			return nil, err
		}
		revisions[key] = revision
	}
	return revisions, rows.Err()
}

// CompareSettingRevision atomically replaces a manager setting only if its row revision equals expectedRev
// (0 means the row must not exist yet), returning the new row revision and true on success.
// Works for all JSON shapes (arrays, maps, objects) without changing the stored JSON format.
func (d *DB) CompareSettingRevision(ctx context.Context, key string, expectedRev int64, value any) (int64, bool, error) {
	if d.sets == HubSet {
		return 0, false, errors.New("compare setting revision requires a manager database")
	}
	if isHubKey(key) {
		return 0, false, fmt.Errorf("compare setting revision: %s is a hub key", key)
	}
	if key == ManagerWriterLeaseKey {
		return 0, false, ErrWriterLeaseLost
	}
	raw, err := marshalSettingJSONB(key, value)
	if err != nil {
		return 0, false, err
	}
	if rev, ok, handled, err := d.overlayCompareSettingRevision(ctx, key, expectedRev, raw); handled {
		return rev, ok, err
	}
	if l := d.writerLease.Load(); l != nil || settingmap.Split(d.settingsTable(), key) {
		var rev int64
		var ok bool
		err = pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
			if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
				return err
			}
			var cerr error
			rev, ok, cerr = compareSettingRevisionTx(ctx, tx, d.settingsTable(), key, expectedRev, raw)
			return cerr
		})
		return rev, ok, err
	}
	return compareSettingRevisionRow(ctx, d.pool, d.settingsTable(), key, expectedRev, raw)
}

// CompareSettingsRevisions checks manager settings and commits the writes together. An expected-only key is
// locked but never written; its unchanged revision (0 if absent) is included in the result. A negative or omitted
// expectation on a written key means an unconditional write. Nothing is returned or committed on conflict.
func (d *DB) CompareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any) (map[string]int64, bool, error) {
	return d.compareSettingsRevisions(ctx, expected, values, nil)
}

// after runs in the same transaction, and only if all revisions match. Its error also rolls back the settings.
func (d *DB) compareSettingsRevisions(ctx context.Context, expected map[string]int64, values map[string]any, after func(pgx.Tx) error) (map[string]int64, bool, error) {
	return d.settingsRevisionTransaction(ctx, expected, values, nil, after)
}

// Channel writers lock their receipts before their settings rows, including on cancellation.
// Both hooks run inside the CAS transaction; a failed receipt or settings comparison rolls back both.
func (d *DB) settingsRevisionTransaction(ctx context.Context, expected map[string]int64, values map[string]any, before, after func(pgx.Tx) error) (revs map[string]int64, saved bool, err error) {
	// BeginTxFunc calls Commit only after the callback returns nil. Preserve the underlying cause,
	// but never report rollback solely because that final call returned an error.
	var committing bool
	defer func() {
		if err != nil && (!committing || commitRejected(err)) {
			err = &SettingsRollbackError{Err: err}
		}
	}()
	if d.sets == HubSet {
		return nil, false, errors.New("compare settings revisions requires a manager database")
	}
	keys := slices.Collect(maps.Keys(values))
	var checkAbsent bool
	for key, want := range expected {
		if _, write := values[key]; !write {
			if want < 0 {
				return nil, false, fmt.Errorf("compare settings revisions: expected-only key %q has negative revision", key)
			}
			checkAbsent = checkAbsent || want == 0
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)                 // one lock order for companion rows and writes, the same as PutSettings
	raws := make([][]byte, len(keys)) // nil is a check only; JSON null is the four bytes "null"
	for i, key := range keys {
		if isHubKey(key) {
			return nil, false, fmt.Errorf("compare settings revisions: %s is a hub key", key)
		}
		if key == ManagerWriterLeaseKey {
			return nil, false, ErrWriterLeaseLost
		}
		if value, write := values[key]; write {
			raw, err := marshalSettingJSONB(key, value)
			if err != nil {
				return nil, false, err
			}
			raws[i] = raw
		}
	}
	if before == nil && after == nil {
		if overlayRevs, ok, handled, oerr := d.overlayCompareSettingsRevisions(ctx, expected, keys, raws); handled {
			return overlayRevs, ok, oerr
		}
	}
	table, lease := d.settingsTable(), d.writerLease.Load()
	revs = make(map[string]int64, len(keys))
	err = pgx.BeginTxFunc(ctx, d.pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		if before != nil {
			if err := before(tx); err != nil {
				return err
			}
		}
		if checkAbsent {
			// PostgreSQL has no row to lock for a missing key. Only a read-only absence check needs this fence:
			// inserts (including older binaries) take ROW EXCLUSIVE, and a checked *write* of a missing row
			// uses the primary key instead. Acquire before even the writer lease (FOR KEY SHARE). EXCLUSIVE also
			// orders against row lockers that can later write; plain reads still run. Check on a fresh snapshot.
			if _, err := tx.Exec(ctx, `LOCK TABLE `+table+` IN EXCLUSIVE MODE`); err != nil {
				return err
			}
		}
		if err := d.checkWriterLeaseTx(ctx, tx, lease); err != nil {
			return err
		}
		for i, key := range keys {
			want, check := expected[key]
			var rev int64
			switch {
			case raws[i] == nil:
				err := tx.QueryRow(ctx, `SELECT revision FROM `+table+` WHERE key = $1 FOR SHARE`, key).Scan(&rev)
				if err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
				if rev != want {
					return ErrSettingRevisionConflict
				}
			case check && want >= 0:
				var ok bool
				var err error
				rev, ok, err = compareSettingRevisionTx(ctx, tx, table, key, want, raws[i])
				if err != nil {
					return err
				}
				if !ok {
					return ErrSettingRevisionConflict
				}
			case settingmap.Split(table, key):
				var err error
				rev, _, err = settingmap.Put(ctx, tx, key, raws[i], -1)
				if err != nil {
					return err
				}
			default:
				if err := tx.QueryRow(ctx, `INSERT INTO `+table+` (key, value, updated_at) VALUES ($1, $2::jsonb, now())
					ON CONFLICT (key) DO UPDATE SET value = $2::jsonb, updated_at = now()
					RETURNING revision`, key, raws[i]).Scan(&rev); err != nil {
					return err
				}
			}
			revs[key] = rev
		}
		if after != nil {
			if err := after(tx); err != nil {
				return err
			}
		}
		committing = true
		return nil
	})
	if errors.Is(err, ErrSettingRevisionConflict) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return revs, true, nil
}

type settingRowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func compareSettingRevisionTx(ctx context.Context, tx pgx.Tx, table, key string, expectedRev int64, raw json.RawMessage) (int64, bool, error) {
	if settingmap.Split(table, key) {
		if expectedRev < 0 {
			return 0, false, nil
		}
		return settingmap.Put(ctx, tx, key, raw, expectedRev)
	}
	return compareSettingRevisionRow(ctx, tx, table, key, expectedRev, raw)
}

func compareSettingRevisionRow(ctx context.Context, q settingRowQuerier, table, key string, expectedRev int64, raw json.RawMessage) (int64, bool, error) {
	var newRev int64
	var err error
	if expectedRev == 0 {
		err = q.QueryRow(ctx, `INSERT INTO `+table+` (key, value, updated_at) VALUES ($1, $2::jsonb, now())
			ON CONFLICT (key) DO NOTHING RETURNING revision`, key, raw).Scan(&newRev)
	} else {
		err = q.QueryRow(ctx, `UPDATE `+table+` SET value = $2::jsonb, updated_at = now()
			WHERE key = $1 AND revision = $3 RETURNING revision`, key, raw, expectedRev).Scan(&newRev)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return newRev, true, nil
}

func compareSetting(ctx context.Context, q pgx.Tx, table, key string, revision int64, raw json.RawMessage) (bool, error) {
	if settingmap.Split(table, key) {
		return false, fmt.Errorf("compare setting %s: member maps require CompareSettingRevision", key)
	}
	tag, err := q.Exec(ctx, `INSERT INTO `+table+` AS s (key, value, updated_at)
		SELECT $1, $2::jsonb, now() WHERE $3::bigint = 0
		ON CONFLICT (key) DO UPDATE SET value = $2::jsonb, updated_at = now()
		WHERE COALESCE((s.value->>'revision')::bigint, 0) = $3`, key, raw, revision)
	if revision != 0 && err == nil && tag.RowsAffected() == 0 {
		tag, err = q.Exec(ctx, `UPDATE `+table+` SET value = $2::jsonb, updated_at = now()
			WHERE key = $1 AND COALESCE((value->>'revision')::bigint, 0) = $3`, key, raw, revision)
	}
	return tag.RowsAffected() == 1, err
}

// PutSettingIfUnset migrates a legacy client preference without overwriting a
// concurrent explicit choice. The unique key arbitrates across manager processes.
func (d *DB) PutSettingIfUnset(ctx context.Context, key string, value any) error {
	if d.sets != HubSet && !isHubKey(key) && d.probationOverlay.isWritable(key) {
		raw, err := marshalSettingJSONB(key, value)
		if err != nil {
			return err
		}
		if handled, err := d.overlayPutSettingIfUnset(ctx, key, raw); handled {
			return err
		}
	}
	if settingmap.Split(d.settingsTable(), key) {
		_, _, err := d.CompareSettingRevision(ctx, key, 0, value)
		return err
	}
	raw, err := marshalSettingJSONB(key, value)
	if err != nil {
		return err
	}
	if l := d.writerLease.Load(); l != nil && d.sets != HubSet && !isHubKey(key) {
		if key == ManagerWriterLeaseKey {
			return ErrWriterLeaseLost
		}
		return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
			if err := d.checkWriterLeaseTx(ctx, tx, l); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO `+d.settingsTable()+` (key, value, updated_at)
				VALUES ($1, $2, now()) ON CONFLICT (key) DO NOTHING`, key, raw)
			return err
		})
	}
	_, err = d.pool.Exec(ctx, `INSERT INTO `+d.settingsTable()+` (key, value, updated_at)
 VALUES ($1, $2, now()) ON CONFLICT (key) DO NOTHING`, key, raw)
	return err
}

// Settings reads several JSON settings in one statement. A caller merging a base
// configuration with a layer therefore sees one statement-consistent generation,
// rather than two reads that a concurrent writer could tear apart.
func (d *DB) Settings(ctx context.Context, keys []string) (map[string]json.RawMessage, error) {
	out := map[string]json.RawMessage{}
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := d.pool.Query(ctx, `SELECT key, `+settingmap.Value(d.settingsTable())+` FROM `+d.settingsTable()+` WHERE key = ANY($1)`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value json.RawMessage
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		out[key] = value
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if d.sets != HubSet {
		d.probationOverlay.applyToMap(out, keys, "")
	}
	return out, nil
}
